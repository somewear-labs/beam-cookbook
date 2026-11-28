package bootstrap

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type fixture struct {
	mu                sync.Mutex
	home, bin, record string
	platform          string
	server            *httptest.Server
	downloads         atomic.Int32
	artifact          []byte
	checksum          string
}

func newFixture(t *testing.T, extra *tar.Header) *fixture {
	t.Helper()
	f := &fixture{home: t.TempDir(), platform: runtime.GOOS + "-" + runtime.GOARCH}
	f.bin = filepath.Join(f.home, "tools")
	f.record = filepath.Join(f.home, "invocation")
	if err := os.Mkdir(f.bin, 0700); err != nil {
		t.Fatal(err)
	}
	for name, text := range map[string]string{
		"id":   "#!/bin/sh\nprintf '1000\\n'\n",
		"sudo": "#!/bin/sh\n[ \"$1\" != -- ] || shift\nexec \"$@\"\n",
	} {
		if err := os.WriteFile(filepath.Join(f.bin, name), []byte(text), 0700); err != nil {
			t.Fatal(err)
		}
	}
	var buffer bytes.Buffer
	compressed := gzip.NewWriter(&buffer)
	archive := tar.NewWriter(compressed)
	files := map[string]string{
		"grid-shell-wizard":                                    "#!/bin/sh\nprintf '%s\\n' \"$@\" > \"$BOOTSTRAP_RECORD\"\n[ ! -t 0 ] || printf 'tty\\n' >> \"$BOOTSTRAP_RECORD\"\n",
		"grid-shell-wizard.json":                               "{\"schemaVersion\":1,\"fileServer\":\"https://example.com/release\",\"wizardVersion\":\"0.2.0+sha256.0123456789ab\"}\n",
		"THIRD_PARTY_NOTICES.txt":                              "test\n",
		"bundle/firmware/manifest.json":                        "{}",
		"bundle/firmware/application/pc02-app_update.bin":      "app",
		"bundle/firmware/network/pc02-net_core_app_update.bin": "net",
		"bundle/install.json":                                  "{}\n", "bundle/beam.tar.gz": "beam", "bundle/rpc.tar.gz": "rpc",
	}
	for name, text := range files {
		if err := archive.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(text))}); err != nil {
			t.Fatal(err)
		}
		if _, err := archive.Write([]byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	if extra != nil {
		if err := archive.WriteHeader(extra); err != nil {
			t.Fatal(err)
		}
	}
	if err := archive.Close(); err != nil {
		t.Fatal(err)
	}
	if err := compressed.Close(); err != nil {
		t.Fatal(err)
	}
	f.artifact = buffer.Bytes()
	f.checksum = fmt.Sprintf("%x", sha256.Sum256(f.artifact))
	source, err := os.ReadFile("install.sh")
	if err != nil {
		t.Fatal(err)
	}
	f.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		platformArchive := "/" + f.platform + ".tar.gz"
		switch {
		case r.URL.Path == "/install.sh":
			_, _ = w.Write(source)
		case r.URL.Path == platformArchive+".sha256":
			fmt.Fprintln(w, f.checksum)
		case r.URL.Path == platformArchive:
			f.downloads.Add(1)
			http.ServeContent(w, r, "bundle.tar.gz", time.Time{}, bytes.NewReader(f.artifact))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.server.Close)
	return f
}

func (f *fixture) env() []string {
	var result []string
	for _, value := range os.Environ() {
		key := strings.SplitN(value, "=", 2)[0]
		switch key {
		case "HOME", "PATH", "SHELL", "XDG_CACHE_HOME", "XDG_DATA_HOME", "GRID_SHELL_FILE_SERVER", "BOOTSTRAP_RECORD":
		default:
			result = append(result, value)
		}
	}
	return append(result, "HOME="+f.home, "PATH="+f.bin+":"+os.Getenv("PATH"), "SHELL=/bin/zsh", "BOOTSTRAP_RECORD="+f.record)
}

func (f *fixture) run(args ...string) ([]byte, error) {
	command := exec.Command("sh", append([]string{"install.sh", "setup", "--file-server", f.server.URL}, args...)...)
	command.Env = f.env()
	return command.CombinedOutput()
}

func TestBootstrapResolvesLatestRelease(t *testing.T) {
	for _, value := range []string{"20261128T171201Z", "../20261128", "20261128\n20261129"} {
		t.Run(value, func(t *testing.T) {
			f := newFixture(t, nil)
			var reads atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/latest/release.txt":
					if reads.Add(1) == 1 {
						fmt.Fprintln(w, value)
					} else {
						fmt.Fprintln(w, "20261129")
					}
				case "/20261128T171201Z/" + f.platform + ".tar.gz.sha256":
					fmt.Fprintln(w, f.checksum)
				case "/20261128T171201Z/" + f.platform + ".tar.gz":
					w.Write(f.artifact)
				default:
					t.Errorf("unexpected request to %s", r.URL.Path)
					http.NotFound(w, r)
				}
			}))
			defer server.Close()
			out, err := f.run("--file-server", server.URL+"/latest", "--install-only")
			if value == "20261128T171201Z" {
				if err != nil {
					t.Fatalf("install failed: %v\n%s", err, out)
				}
			} else if err == nil || !strings.Contains(string(out), "Invalid latest release ID") {
				t.Fatalf("expected invalid pointer error: %v\n%s", err, out)
			}
			if reads.Load() != 1 {
				t.Fatalf("read latest pointer %d times", reads.Load())
			}
		})
	}
}

func TestInstallsOnUserPathAndPreservesConfiguration(t *testing.T) {
	f := newFixture(t, nil)
	for _, args := range [][]string{{"--install-only"}, {"--role", "operator", "--install-only"}} {
		output, err := f.run(args...)
		if err != nil {
			t.Fatalf("%v: %s", err, output)
		}
	}
	launcher := filepath.Join(f.home, ".local/bin/grid-shell-wizard")
	resolved, err := filepath.EvalSymlinks(launcher)
	if err != nil {
		t.Fatal(err)
	}
	realHome, err := filepath.EvalSymlinks(f.home)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(resolved, filepath.Join(realHome, ".local/share/grid-shell-wizard/releases")+string(os.PathSeparator)) {
		t.Fatal(resolved)
	}
	for _, name := range []string{"grid-shell", "grid-rpc"} {
		target, err := filepath.EvalSymlinks(filepath.Join(f.home, ".local/bin", name))
		if err != nil || target != resolved {
			t.Fatalf("%s: %s, %v", name, target, err)
		}
	}
	config, err := os.ReadFile(filepath.Join(filepath.Dir(resolved), "grid-shell-wizard.json"))
	if err != nil || !strings.Contains(string(config), "https://example.com/release") {
		t.Fatalf("config: %s %v", config, err)
	}
	for _, image := range []string{"bundle/firmware/application/pc02-app_update.bin", "bundle/firmware/network/pc02-net_core_app_update.bin"} {
		if _, err := os.Stat(filepath.Join(filepath.Dir(resolved), filepath.FromSlash(image))); err != nil {
			t.Fatal("bundled firmware missing", err)
		}
	}
	profile, err := os.ReadFile(filepath.Join(f.home, ".zprofile"))
	if err != nil || strings.Count(string(profile), `export PATH="$HOME/.local/bin:$PATH"`) != 1 {
		t.Fatalf("profile: %s %v", profile, err)
	}
	if f.downloads.Load() != 1 {
		t.Fatalf("downloaded again: %d", f.downloads.Load())
	}
	logPath := filepath.Join(f.home, ".somewear/grid-shell/log/wizard-bootstrap.log")
	logData, err := os.ReadFile(logPath)
	if err != nil || !strings.Contains(string(logData), "install: verified release") || !strings.Contains(string(logData), "install: complete; mode=installOnly") {
		t.Fatalf("installer log: %s %v", logData, err)
	}
	if info, err := os.Stat(logPath); err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("installer log permissions: %v %v", info, err)
	}
	if _, err := os.Stat(f.record); !os.IsNotExist(err) {
		t.Fatal("install-only started setup")
	}
}

func TestCleanupRemovesOnlyOlderManagedReleases(t *testing.T) {
	f := newFixture(t, nil)
	if output, err := f.run("--install-only"); err != nil {
		t.Fatalf("install: %v: %s", err, output)
	}
	cache := filepath.Join(f.home, ".cache/grid-shell-wizard")
	releases := filepath.Join(f.home, ".local/share/grid-shell-wizard/releases")
	staleHash := strings.Repeat("a", 64)
	staleName := f.platform + "-" + staleHash
	staleArchive := filepath.Join(cache, staleName+".tar.gz")
	staleRelease := filepath.Join(releases, staleName)
	unknownRelease := filepath.Join(releases, "unmanaged")
	for _, dir := range []string{staleRelease, unknownRelease} {
		if err := os.Mkdir(dir, 0700); err != nil {
			t.Fatal(err)
		}
	}
	for path, contents := range map[string]string{
		staleArchive: "old archive",
		filepath.Join(staleRelease, ".grid-shell-wizard-install"): staleHash,
		filepath.Join(unknownRelease, "keep"):                     "unmanaged",
	} {
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := f.run("--cleanup", "--install-only"); err != nil {
		t.Fatalf("cleanup: %v: %s", err, output)
	}
	for _, path := range []string{staleArchive, staleRelease} {
		if _, err := os.Stat(path); !os.IsNotExist(err) {
			t.Fatalf("old managed item remained: %s: %v", path, err)
		}
	}
	for _, path := range []string{
		filepath.Join(cache, f.platform+"-"+f.checksum+".tar.gz"),
		filepath.Join(releases, f.platform+"-"+f.checksum),
		filepath.Join(unknownRelease, "keep"),
	} {
		if _, err := os.Stat(path); err != nil {
			t.Fatalf("preserved item missing: %s: %v", path, err)
		}
	}
	if f.downloads.Load() != 1 {
		t.Fatalf("current archive downloaded again: %d", f.downloads.Load())
	}
}

func TestResumesAnInterruptedArchive(t *testing.T) {
	f := newFixture(t, nil)
	arch := runtime.GOARCH
	cache := filepath.Join(f.home, ".cache/grid-shell-wizard")
	if err := os.MkdirAll(cache, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(cache, fmt.Sprintf("%s-%s-%s.tar.gz", runtime.GOOS, arch, f.checksum))
	if err := os.WriteFile(path, f.artifact[:len(f.artifact)/2], 0600); err != nil {
		t.Fatal(err)
	}
	output, err := f.run("--role", "operator", "--install-only")
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	actual, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(actual, f.artifact) {
		t.Fatal("resumed archive differs", err)
	}
}

func TestRejectsTamperedDownloadsAndArchiveLinks(t *testing.T) {
	t.Run("checksum", func(t *testing.T) {
		f := newFixture(t, nil)
		f.mu.Lock()
		f.checksum = strings.Repeat("a", 64)
		f.mu.Unlock()
		output, err := f.run("--role", "operator", "--install-only")
		if err == nil || !strings.Contains(string(output), "checksum mismatch") {
			t.Fatalf("%v: %s", err, output)
		}
		logData, err := os.ReadFile(filepath.Join(f.home, ".somewear/grid-shell/log/wizard-bootstrap.log"))
		if err != nil || !strings.Contains(string(logData), "install: failed; error=Release checksum mismatch") {
			t.Fatalf("missing failure log: %s %v", logData, err)
		}
	})
	t.Run("links", func(t *testing.T) {
		f := newFixture(t, &tar.Header{Name: "bundle", Typeflag: tar.TypeSymlink, Linkname: "/tmp"})
		output, err := f.run("--role", "operator", "--install-only")
		if err == nil || !strings.Contains(string(output), "Links are not allowed") {
			t.Fatalf("%v: %s", err, output)
		}
	})
	t.Run("traversal", func(t *testing.T) {
		f := newFixture(t, &tar.Header{Name: "../outside", Mode: 0600})
		if output, err := f.run("--role", "operator", "--install-only"); err == nil {
			t.Fatalf("accepted traversal: %s", output)
		}
		if _, err := os.Stat(filepath.Join(f.home, ".local/share/grid-shell-wizard/releases/outside")); !os.IsNotExist(err) {
			t.Fatal("archive escaped staging")
		}
	})
}

func TestPreservesUnmanagedCommand(t *testing.T) {
	for _, name := range []string{"grid-shell-wizard", "grid-shell", "grid-rpc"} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t, nil)
			launcher := filepath.Join(f.home, ".local/bin", name)
			if err := os.MkdirAll(filepath.Dir(launcher), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(launcher, []byte("keep me"), 0700); err != nil {
				t.Fatal(err)
			}
			if output, err := f.run("--role", "operator", "--install-only"); err == nil {
				t.Fatalf("overwrote command: %s", output)
			}
			data, _ := os.ReadFile(launcher)
			if string(data) != "keep me" {
				t.Fatal("existing command changed")
			}
			if name != "grid-shell-wizard" {
				if _, err := os.Lstat(filepath.Join(f.home, ".local/bin/grid-shell-wizard")); !os.IsNotExist(err) {
					t.Fatal("changed wizard launcher before checking all command conflicts")
				}
			}
		})
	}
}

func TestCurlPipeHandsTerminalToSetup(t *testing.T) {
	if _, err := exec.LookPath("script"); err != nil {
		t.Skip("script utility unavailable")
	}
	f := newFixture(t, nil)
	pipeline := `curl -fsSL "$1/install.sh" | sh -s -- setup --file-server "$1"`
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var command *exec.Cmd
	if runtime.GOOS == "darwin" {
		command = exec.CommandContext(ctx, "script", "-q", "/dev/null", "sh", "-c", pipeline, "bootstrap", f.server.URL)
	} else {
		quoted := strings.ReplaceAll(f.server.URL, "'", "'\\''")
		command = exec.CommandContext(ctx, "script", "-q", "-e", "-c", "sh -c '"+pipeline+"' bootstrap '"+quoted+"'", "/dev/null")
	}
	command.WaitDelay = time.Second
	command.Env = f.env()
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	output := &terminalOutput{input: input}
	command.Stdout, command.Stderr = output, output
	if err := command.Run(); err != nil {
		t.Fatalf("pipeline: %v: %s", err, output.String())
	}
	data, err := os.ReadFile(f.record)
	if err != nil || string(data) != "setup\ntty\n" {
		t.Fatalf("setup invocation: %q %v; output: %s", data, err, output.String())
	}
}

type terminalOutput struct {
	buffer bytes.Buffer
	input  io.Writer
	once   sync.Once
}

func (o *terminalOutput) Write(data []byte) (int, error) {
	n, err := o.buffer.Write(data)
	if strings.Contains(o.String(), "Choose a number:") {
		o.once.Do(func() { _, _ = io.WriteString(o.input, "1\n") })
	}
	return n, err
}

func (o *terminalOutput) String() string { return o.buffer.String() }

func TestInstallsRemoteWizardForLinux(t *testing.T) {
	f := newFixture(t, nil)
	f.platform = "linux-arm64"
	uname := "#!/bin/sh\ncase \"$1\" in -s) echo Linux ;; -m) echo aarch64 ;; *) exit 1 ;; esac\n"
	if err := os.WriteFile(filepath.Join(f.bin, "uname"), []byte(uname), 0700); err != nil {
		t.Fatal(err)
	}
	operatorOutput, err := f.run("--role", "operator", "--install-only")
	if err != nil {
		t.Fatalf("operator: %v: %s", err, operatorOutput)
	}
	output, err := f.run("--role", "remote", "--install-only")
	if err != nil {
		t.Fatalf("%v: %s", err, output)
	}
	if f.downloads.Load() != 1 {
		t.Fatalf("linux archive downloaded %d times", f.downloads.Load())
	}
	launcher := filepath.Join(f.home, ".local/bin/grid-shell-wizard")
	resolved, err := filepath.EvalSymlinks(launcher)
	if err != nil || filepath.Base(resolved) != "grid-shell-wizard" {
		t.Fatalf("%s: %v", resolved, err)
	}
	if _, err := os.Lstat(filepath.Join(f.home, ".local/bin/grid-operator-wizard")); !os.IsNotExist(err) {
		t.Fatal("installed a separate GCS command")
	}
}

func TestBashPathAvailableInLoginAndInteractiveShells(t *testing.T) {
	f := newFixture(t, nil)
	for repeat := 0; repeat < 2; repeat++ {
		command := exec.Command("sh", "install.sh", "--file-server", f.server.URL, "--role", "operator", "--install-only")
		env := f.env()
		for i, value := range env {
			if strings.HasPrefix(value, "SHELL=") {
				env[i] = "SHELL=/bin/bash"
			}
		}
		command.Env = env
		if output, err := command.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, output)
		}
	}
	for _, name := range []string{".profile", ".bashrc"} {
		body, err := os.ReadFile(filepath.Join(f.home, name))
		if err != nil || strings.Count(string(body), `export PATH="$HOME/.local/bin:$PATH"`) != 1 {
			t.Fatalf("%s: %v", name, err)
		}
		command := exec.Command("sh", "-c", `. "$HOME/`+name+`"; command -v grid-shell-wizard`)
		command.Env = f.env()
		output, err := command.CombinedOutput()
		if err != nil || strings.TrimSpace(string(output)) != filepath.Join(f.home, ".local/bin/grid-shell-wizard") {
			t.Fatalf("PATH did not select user wizard: %s %v", output, err)
		}
	}
}

func TestUpgradeDownloadsLatestWizardAndPassesVerifiedBundle(t *testing.T) {
	for _, action := range []string{"upgrade", "update"} {
		t.Run(action, func(t *testing.T) {
			f := newFixture(t, nil)
			command := exec.Command("sh", "install.sh", action, "--file-server", f.server.URL, "--", "--yes", "--state", "/private/saved-state")
			command.Env = f.env()
			if output, err := command.CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, output)
			}
			data, err := os.ReadFile(f.record)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) > 0 && lines[len(lines)-1] == "tty" {
				lines = lines[:len(lines)-1]
			}
			if len(lines) != 6 || lines[0] != "upgrade" || lines[1] != "--bundle" || !strings.HasSuffix(lines[2], "/bundle") || strings.Join(lines[3:], " ") != "--yes --state /private/saved-state" {
				t.Fatalf("upgrade invocation: %q", data)
			}
			if f.downloads.Load() != 1 {
				t.Fatalf("downloads: %d", f.downloads.Load())
			}
		})
	}
}

func TestUpgradeReportsWizardVersionTransition(t *testing.T) {
	f := newFixture(t, nil)
	launcher := filepath.Join(f.home, ".local/bin/grid-shell-wizard")
	release := filepath.Join(f.home, ".local/share/grid-shell-wizard/releases", f.platform+"-"+strings.Repeat("a", 64))
	if err := os.MkdirAll(release, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(launcher), 0700); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(release, "grid-shell-wizard")
	if err := os.WriteFile(old, []byte("old executable"), 0700); err != nil {
		t.Fatal(err)
	}
	oldMetadata := fmt.Sprintf("{\"wizardVersion\": \"0.1.0+sha256.%s\"}", strings.Repeat("b", 64))
	if err := os.WriteFile(filepath.Join(release, "grid-shell-wizard.json"), []byte(oldMetadata), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(old, launcher); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Grid Shell Wizard update available\n  0.1.0 (bbbbbbbbbbbb) -> 0.2.0 (0123456789ab)",
		"Grid Shell Wizard is up to date: 0.2.0 (0123456789ab).",
	} {
		command := exec.Command("sh", "install.sh", "upgrade", "--file-server", f.server.URL, "--install-only")
		command.Env = f.env()
		output, err := command.CombinedOutput()
		if err != nil || !strings.Contains(string(output), want) {
			t.Fatalf("expected %q: %s (%v)", want, output, err)
		}
	}
}
