package main

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

const scriptMaxBytes = 4 * 1024 * 1024
const scriptMaxEntries = 127

type scriptEntry struct {
	Name string
	Data []byte
}
type packageAcceptance struct {
	PackageID string `json:"packageId"`
	ParcelID  int    `json:"parcelId"`
}
type receivedArchive struct {
	PackageID     string `json:"packageId"`
	SourceUserID  int64  `json:"sourceUserId"`
	WorkspaceID   int    `json:"workspaceId"`
	ArchiveName   string `json:"archiveName"`
	FilePath      string `json:"filePath"`
	ArchiveSha256 string `json:"archiveSha256"`
}

func newScriptID() (string, error) {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	b[6] = (b[6] & 15) | 64
	b[8] = (b[8] & 63) | 128
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), nil
}
func validScriptID(id string) bool {
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return false
	}
	raw, err := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
	return err == nil && len(raw) == 16
}
func validScriptPath(name string) bool {
	for _, r := range name {
		if r < 32 || r == 127 {
			return false
		}
	}
	return name != "" && name != "." && !strings.ContainsAny(name, "\\:\x00\r\n") && !strings.HasPrefix(name, "/") && path.Clean(name) == name && name != ".." && !strings.HasPrefix(name, "../") && len(name) <= 1024
}
func scriptHash(data []byte) string { sum := sha256.Sum256(data); return hex.EncodeToString(sum[:]) }

func scriptArchive(id string, entries []scriptEntry) ([]byte, error) {
	if !validScriptID(id) || len(entries) == 0 || len(entries) > scriptMaxEntries {
		return nil, fmt.Errorf("invalid package ID or entry count")
	}
	var contents strings.Builder
	total := 0
	seen := map[string]bool{}
	for _, e := range entries {
		if !validScriptPath(e.Name) || e.Name == "MANIFEST/manifest.xml" || seen[e.Name] {
			return nil, fmt.Errorf("invalid or duplicate entry %q", e.Name)
		}
		seen[e.Name] = true
		total += len(e.Data)
		if len(e.Data) > 2*1024*1024 || total > scriptMaxBytes {
			return nil, fmt.Errorf("script package exceeds file limits")
		}
		var escaped bytes.Buffer
		_ = xml.EscapeText(&escaped, []byte(e.Name))
		fmt.Fprintf(&contents, `<Content ignore="false" zipEntry="%s"/>`, escaped.String())
	}
	manifest := fmt.Sprintf(`<MissionPackageManifest version="2"><Configuration><Parameter name="uid" value="%s"/><Parameter name="name" value="Grid script"/><Parameter name="onReceiveImport" value="false"/></Configuration><Contents>%s</Contents></MissionPackageManifest>`, id, contents.String())
	var out bytes.Buffer
	archive := zip.NewWriter(&out)
	for _, e := range append([]scriptEntry{{"MANIFEST/manifest.xml", []byte(manifest)}}, entries...) {
		file, err := archive.Create(e.Name)
		if err != nil {
			return nil, err
		}
		if _, err = file.Write(e.Data); err != nil {
			return nil, err
		}
	}
	if err := archive.Close(); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}
func readScriptEntries(data []byte) ([]scriptEntry, error) {
	archive, err := zip.NewReader(bytes.NewReader(data), int64(len(data)))
	if err != nil {
		return nil, err
	}
	if len(archive.File) > scriptMaxEntries+1 {
		return nil, fmt.Errorf("too many ZIP entries")
	}
	var entries []scriptEntry
	total := 0
	seen := map[string]bool{}
	for _, f := range archive.File {
		if !validScriptPath(f.Name) || seen[f.Name] || f.Mode()&os.ModeSymlink != 0 {
			return nil, fmt.Errorf("unsafe ZIP entry")
		}
		seen[f.Name] = true
		reader, err := f.Open()
		if err != nil {
			return nil, err
		}
		b, err := io.ReadAll(io.LimitReader(reader, 2*1024*1024+1))
		reader.Close()
		if err != nil {
			return nil, err
		}
		total += len(b)
		if len(b) > 2*1024*1024 || total > scriptMaxBytes {
			return nil, fmt.Errorf("ZIP expansion exceeds limits")
		}
		if f.Name != "MANIFEST/manifest.xml" {
			entries = append(entries, scriptEntry{f.Name, b})
		}
	}
	return entries, nil
}
func localScriptBundle(localPath, entrypoint string) ([]scriptEntry, string, error) {
	info, err := os.Lstat(localPath)
	if err != nil {
		return nil, "", err
	}
	var entries []scriptEntry
	if info.Mode().IsRegular() {
		if entrypoint != "" {
			return nil, "", fmt.Errorf("entrypoint is only needed for a directory")
		}
		entrypoint = filepath.Base(localPath)
		if info.Size() > 2*1024*1024 {
			return nil, "", fmt.Errorf("script exceeds 2 MiB")
		}
		b, err := os.ReadFile(localPath)
		if err != nil {
			return nil, "", err
		}
		entries = append(entries, scriptEntry{entrypoint, b})
	} else if info.IsDir() {
		if !validScriptPath(entrypoint) {
			return nil, "", fmt.Errorf("a directory requires a relative entrypoint")
		}
		total := int64(0)
		err = filepath.WalkDir(localPath, func(p string, d os.DirEntry, walkErr error) error {
			if walkErr != nil {
				return walkErr
			}
			if d.IsDir() {
				return nil
			}
			i, err := d.Info()
			if err != nil {
				return err
			}
			if !i.Mode().IsRegular() {
				return fmt.Errorf("only regular files are supported: %s", p)
			}
			total += i.Size()
			if i.Size() > 2*1024*1024 || total > scriptMaxBytes || len(entries) >= scriptMaxEntries {
				return fmt.Errorf("bundle exceeds file limits")
			}
			rel, err := filepath.Rel(localPath, p)
			if err != nil {
				return err
			}
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			entries = append(entries, scriptEntry{filepath.ToSlash(rel), b})
			return nil
		})
		if err != nil {
			return nil, "", err
		}
	} else {
		return nil, "", fmt.Errorf("stage a regular file or directory")
	}
	for _, e := range entries {
		if e.Name == entrypoint {
			return entries, entrypoint, nil
		}
	}
	return nil, "", fmt.Errorf("entrypoint not found in bundle")
}
func beamScriptJSON(beamURL, route string, result any) error {
	resp, err := beamHTTPClient.Get(strings.TrimRight(beamURL, "/") + route)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Beam HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 2*1024*1024)).Decode(result)
}
func sendScriptArchive(beamURL string, target int64, data []byte) (packageAcceptance, error) {
	var accepted packageAcceptance
	resp, err := beamHTTPClient.Post(strings.TrimRight(beamURL, "/")+"/api/mission-packages?targetUserId="+fmt.Sprint(target), "application/zip", bytes.NewReader(data))
	if err != nil {
		return accepted, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusAccepted {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 256))
		return accepted, fmt.Errorf("Beam HTTP %d: %s", resp.StatusCode, b)
	}
	err = json.NewDecoder(io.LimitReader(resp.Body, 4096)).Decode(&accepted)
	return accepted, err
}
func receiveScriptArchive(name string) ([]byte, error) {
	if !filepath.IsAbs(name) {
		return nil, fmt.Errorf("Beam did not provide an absolute local file path")
	}
	info, err := os.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > 8_000_000 {
		return nil, fmt.Errorf("received archive is not a bounded regular file")
	}
	file, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	b, err := io.ReadAll(io.LimitReader(file, 8_000_001))
	if len(b) > 8_000_000 {
		return nil, fmt.Errorf("archive too large")
	}
	return b, err
}
