package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type firmwareImage struct {
	File    string `json:"file"`
	SHA256  string `json:"sha256"`
	Version string `json:"version"`
	path    string
}

type nodeFirmware struct {
	SchemaVersion int           `json:"schemaVersion"`
	Hardware      string        `json:"hardwareFlavor"`
	Application   firmwareImage `json:"application"`
	Network       firmwareImage `json:"network"`
}

func loadNodeFirmware(manifest, hardware, state string) (*nodeFirmware, error) {
	absolute, err := filepath.Abs(manifest)
	if err != nil {
		return nil, err
	}
	root, err := filepath.EvalSymlinks(filepath.Dir(absolute))
	if err != nil {
		return nil, err
	}
	name, err := regularBundleFile(root, filepath.Base(absolute))
	if err != nil {
		return nil, err
	}
	source, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer source.Close()
	data, err := io.ReadAll(io.LimitReader(source, 65537))
	if err != nil {
		return nil, err
	}
	if len(data) > 65536 {
		return nil, errors.New("firmware manifest exceeds 64 KiB; provide a wizard JSON manifest, not a .bin image")
	}
	var plan nodeFirmware
	decoder := json.NewDecoder(bytes.NewReader(data))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&plan); err != nil {
		return nil, err
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return nil, errors.New("unexpected firmware manifest content")
	}
	if plan.SchemaVersion != 1 || plan.Hardware == "" || (hardware != "" && plan.Hardware != hardware) {
		return nil, errors.New("firmware manifest hardware does not match the attached Node")
	}
	destination := filepath.Join(state, "firmware", digest(data))
	if err := privateDir(destination); err != nil {
		return nil, err
	}
	images := []*firmwareImage{&plan.Application}
	if plan.Network.File != "" || plan.Network.SHA256 != "" || plan.Network.Version != "" {
		images = append(images, &plan.Network)
	}
	for _, image := range images {
		if !safeRelative(image.File) || !strings.HasSuffix(image.File, ".bin") || !shaPattern.MatchString(image.SHA256) || image.Version == "" || strings.ContainsAny(image.Version, "\r\n") {
			return nil, errors.New("firmware image requires a relative .bin file, SHA256, and expected version")
		}
		path, err := regularBundleFile(root, image.File)
		if err != nil {
			return nil, err
		}
		file, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		contents, readErr := io.ReadAll(io.LimitReader(file, (64<<20)+1))
		file.Close()
		if readErr != nil {
			return nil, readErr
		}
		if len(contents) == 0 || len(contents) > 64<<20 || digest(contents) != image.SHA256 {
			return nil, fmt.Errorf("firmware image checksum or size invalid: %s", image.File)
		}
		imageDir := filepath.Join(destination, image.SHA256)
		if err := privateDir(imageDir); err != nil {
			return nil, err
		}
		image.path = filepath.Join(imageDir, filepath.Base(image.File))
		if err := atomicWrite(image.path, contents, 0600); err != nil {
			return nil, err
		}
	}
	return &plan, nil
}

func (image firmwareImage) verify() error {
	data, err := os.ReadFile(image.path)
	if err != nil {
		return err
	}
	if digest(data) != image.SHA256 {
		return errors.New("staged firmware checksum changed; DFU stopped")
	}
	return nil
}

func (w *wizard) writeDFULog(component string, data []byte) (string, error) {
	path := filepath.Join(w.o.State, "dfu-"+strings.ToLower(component)+".log")
	return path, atomicWrite(path, data, 0600)
}

func (w *wizard) saveDFULog(component string, data []byte) string {
	path, err := w.writeDFULog(component, data)
	if err != nil {
		return "could not save log: " + err.Error()
	}
	return path
}
