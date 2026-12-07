// Command package-cli builds the standalone CLI archives without server or C dependencies.
package main

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	releaseVersion = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	imageRef       = regexp.MustCompile(`^[a-z0-9][a-z0-9_./:@-]*$`)
)

func main() {
	if len(os.Args) != 2 {
		fatal(fmt.Errorf("usage: package-cli output"))
	}
	if err := run(os.Args[1]); err != nil {
		fatal(err)
	}
}

func fatal(err error) { fmt.Fprintln(os.Stderr, err); os.Exit(1) }

func archiveName(target, arch, version string) (string, error) {
	if target != "darwin" && target != "linux" && target != "windows" {
		return "", fmt.Errorf("unsupported target %q", target)
	}
	if arch != "amd64" && arch != "arm64" {
		return "", fmt.Errorf("unsupported architecture %q", arch)
	}
	if !releaseVersion.MatchString(version) {
		return "", fmt.Errorf("expected a vMAJOR.MINOR.PATCH tag")
	}
	suffix := ".tar.gz"
	if target == "windows" {
		suffix = ".zip"
	}
	return fmt.Sprintf("porcupine-cli-%s-%s-%s%s", version, target, arch, suffix), nil
}

func run(output string) error {
	versionFile, err := os.ReadFile("VERSION")
	if err != nil {
		return err
	}
	version := "v" + strings.TrimSpace(string(versionFile))
	if !releaseVersion.MatchString(version) {
		return fmt.Errorf("VERSION must contain MAJOR.MINOR.PATCH")
	}
	imageFile, err := os.ReadFile("RESTORE_IMAGE")
	if err != nil {
		return err
	}
	image := strings.TrimSpace(string(imageFile))
	if !imageRef.MatchString(image) {
		return fmt.Errorf("RESTORE_IMAGE must contain a Docker image reference")
	}
	license, err := os.ReadFile("LICENSE")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(output, 0755); err != nil {
		return err
	}
	var checksums strings.Builder
	for _, target := range []string{"darwin", "linux", "windows"} {
		for _, arch := range []string{"amd64", "arm64"} {
			filename, err := archiveName(target, arch, version)
			if err != nil {
				return err
			}
			archive := filepath.Join(output, filename)
			if err := buildArchive(target, arch, version, image, archive, license); err != nil {
				return err
			}
			digest, err := sumArchive(archive)
			if err != nil {
				return err
			}
			fmt.Fprintf(&checksums, "%x  %s\n", digest, filename)
			fmt.Println(archive)
		}
	}
	return os.WriteFile(filepath.Join(output, "SHA256SUMS"), []byte(checksums.String()), 0644)
}

func sumArchive(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, f); err != nil {
		return nil, err
	}
	return digest.Sum(nil), nil
}

func buildArchive(target, arch, version, image, archive string, license []byte) error {
	dir, err := os.MkdirTemp("", "porcupine-cli-package-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	name := "porcupine"
	if target == "windows" {
		name += ".exe"
	}
	binary := filepath.Join(dir, name)
	ldflags := "-s -w -X main.version=" + version + " -X main.defaultRestoreImage=" + image
	cmd := exec.Command("go", "build", "-trimpath", "-buildvcs=false", "-ldflags", ldflags, "-o", binary, "./cmd/porcupine")
	cmd.Env = append(os.Environ(), "GOOS="+target, "GOARCH="+arch, "CGO_ENABLED=0")
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	data, err := os.ReadFile(binary)
	if err != nil {
		return err
	}
	return writeArchive(archive, target == "windows", []archiveEntry{
		{name: name, data: data, mode: 0755},
		{name: "LICENSE", data: license, mode: 0644},
	})
}

type archiveEntry struct {
	name string
	data []byte
	mode os.FileMode
}

func writeArchive(path string, windows bool, entries []archiveEntry) (err error) {
	output, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() {
		if e := output.Close(); err == nil {
			err = e
		}
	}()
	if windows {
		writer := zip.NewWriter(output)
		defer func() {
			if e := writer.Close(); err == nil {
				err = e
			}
		}()
		for _, file := range entries {
			header := &zip.FileHeader{Name: file.name, Method: zip.Deflate}
			header.SetMode(file.mode)
			entry, err := writer.CreateHeader(header)
			if err != nil {
				return err
			}
			if _, err := entry.Write(file.data); err != nil {
				return err
			}
		}
		return nil
	}
	compressed := gzip.NewWriter(output)
	defer func() {
		if e := compressed.Close(); err == nil {
			err = e
		}
	}()
	writer := tar.NewWriter(compressed)
	defer func() {
		if e := writer.Close(); err == nil {
			err = e
		}
	}()
	for _, file := range entries {
		header := &tar.Header{Name: file.name, Size: int64(len(file.data)), Mode: int64(file.mode), Typeflag: tar.TypeReg}
		if err := writer.WriteHeader(header); err != nil {
			return err
		}
		if _, err := writer.Write(file.data); err != nil {
			return err
		}
	}
	return nil
}
