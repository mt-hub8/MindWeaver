//go:build packagecheck && arm64

package main

import (
	"archive/zip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
)

// Run after make package-mac. Test the archive a user actually opens, with a
// temporary home and a working directory unrelated to the application.
func TestPackagedMacLauncher(t *testing.T) {
	const name = "MindWeaver-macOS-arm64"
	archive := filepath.Join("..", "..", "dist", name+".zip")
	z, err := zip.OpenReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer z.Close()
	want := []string{"MindWeaver.command", "NOTICE.txt", "README.txt", "SHA256SUMS", "mindweaver", "mindweaver-pdf"}
	var got []string
	for _, file := range z.File {
		if !file.Mode().IsRegular() || file.Name != name+"/"+filepath.Base(file.Name) {
			t.Fatalf("unexpected archive entry %q", file.Name)
		}
		got = append(got, filepath.Base(file.Name))
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		t.Fatalf("Mac archive entries = %q, want %q", got, want)
	}
	home := t.TempDir()
	output := filepath.Join(home, "Downloads", "测试 目录")
	if err := os.MkdirAll(output, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := exec.Command("/usr/bin/unzip", "-q", archive, "-d", output).Run(); err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(output, name)
	check := exec.Command("/usr/bin/shasum", "-a", "256", "-c", "SHA256SUMS")
	check.Dir = bundle
	if err := check.Run(); err != nil {
		t.Fatal("packaged file checksums do not match")
	}
	for range 2 {
		command := exec.Command(filepath.Join(bundle, "MindWeaver.command"))
		command.Dir = home
		command.Env = []string{"HOME=" + home, "PATH=/usr/bin:/bin", "TMPDIR=" + home}
		server := startServeCommand(t, command)
		assertProcessHealth(t, waitForHelperPrefix(t, server, "http://127.0.0.1:"))
		if err := server.command.Process.Signal(os.Interrupt); err != nil {
			t.Fatal(err)
		}
		waitHelper(t, server)
	}
	data := filepath.Join(home, "Library", "Application Support", "MindWeaver")
	for _, path := range []string{"mindweaver.v1.json", "contexts/contexts.sqlite3", "vault"} {
		if _, err := os.Stat(filepath.Join(data, path)); err != nil {
			t.Fatal(err)
		}
	}
	if files, err := os.ReadDir(bundle); err != nil || len(files) != len(want) {
		t.Fatal("launcher wrote into the extracted application directory")
	}
}
