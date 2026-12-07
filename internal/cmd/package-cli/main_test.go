package main

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestArchives(t *testing.T) {
	t.Parallel()
	for _, target := range []string{"darwin", "linux", "windows"} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			name := "porcupine"
			suffix := ".tar.gz"
			if target == "windows" {
				name += ".exe"
				suffix = ".zip"
			}
			files := []archiveEntry{
				{name: name, data: []byte("standalone executable fixture\x00\xff"), mode: 0755},
				{name: "LICENSE", data: []byte("license text fixture"), mode: 0644},
			}
			for _, arch := range []string{"amd64", "arm64"} {
				filename, err := archiveName(target, arch, "v1.2.3")
				if err != nil {
					t.Fatal(err)
				}
				if want := "porcupine-cli-v1.2.3-" + target + "-" + arch + suffix; filename != want {
					t.Fatalf("archive filename = %q, want %q", filename, want)
				}
				archive := filepath.Join(dir, filename)
				if err := writeArchive(archive, target == "windows", files); err != nil {
					t.Fatal(err)
				}
				checkArchive(t, archive, files)
			}
		})
	}
}

func checkArchive(t *testing.T, path string, files []archiveEntry) {
	t.Helper()
	if filepath.Ext(path) == ".zip" {
		zipped, err := zip.OpenReader(path)
		if err != nil {
			t.Fatal(err)
		}
		defer zipped.Close()
		if len(zipped.File) != len(files) {
			t.Fatalf("zip has %d entries, want %d", len(zipped.File), len(files))
		}
		for i, file := range zipped.File {
			want := files[i]
			if file.Name != want.name || file.Mode() != want.mode {
				t.Fatalf("unexpected zip entry %q with mode %v", file.Name, file.Mode())
			}
			entry, err := file.Open()
			if err != nil {
				t.Fatal(err)
			}
			defer entry.Close()
			checkContents(t, entry, want)
		}
		return
	}

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	compressed, err := gzip.NewReader(file)
	if err != nil {
		t.Fatal(err)
	}
	defer compressed.Close()
	archived := tar.NewReader(compressed)
	for _, want := range files {
		header, err := archived.Next()
		if err != nil {
			t.Fatal(err)
		}
		if header.Name != want.name || header.Mode != int64(want.mode) || header.Typeflag != tar.TypeReg {
			t.Fatalf("unexpected tar entry %q with mode %o and type %q", header.Name, header.Mode, header.Typeflag)
		}
		checkContents(t, archived, want)
	}
	if _, err := archived.Next(); err != io.EOF {
		t.Fatalf("expected end of tar archive, got %v", err)
	}
	if _, err := io.Copy(io.Discard, compressed); err != nil {
		t.Fatal(err)
	}
}

func checkContents(t *testing.T, entry io.Reader, want archiveEntry) {
	t.Helper()
	data, err := io.ReadAll(entry)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(data, want.data) {
		t.Fatalf("archive changed contents of %s", want.name)
	}
}

func TestRejectInvalidRelease(t *testing.T) {
	t.Parallel()
	for _, version := range []string{"1.2.3", "v1.2", "v1.2.3 -X other=bad", "../../output"} {
		if _, err := archiveName("linux", "amd64", version); err == nil {
			t.Fatalf("accepted %q", version)
		}
	}
	if _, err := archiveName("linux", "invalid", "v1.2.3"); err == nil {
		t.Fatal("accepted architecture")
	}
	if _, err := archiveName("plan9", "amd64", "v1.2.3"); err == nil {
		t.Fatal("accepted target")
	}
}
