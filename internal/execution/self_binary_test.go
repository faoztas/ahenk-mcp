// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package execution

import (
	"bufio"
	"bytes"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestSelfBinaryRejectsReplacedExecutable(t *testing.T) {
	if os.Getenv("AHENK_TEST_SELF_HASH") == "1" {
		fmt.Fprintln(os.Stdout, "running")
		if _, err := io.ReadFull(os.Stdin, make([]byte, 1)); err != nil {
			os.Exit(2)
		}
		fmt.Fprintln(os.Stdout, SelfBinarySHA256())
		os.Exit(0)
	}
	bin, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	contents, err := os.ReadFile(bin)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "test-image")
	if err := os.WriteFile(path, contents, 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), path, "-test.run=^TestSelfBinaryRejectsReplacedExecutable$")
	cmd.Env = []string{"AHENK_TEST_SELF_HASH=1"}
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	scanner := bufio.NewScanner(output)
	if !scanner.Scan() || scanner.Text() != "running" {
		t.Fatal("image helper did not start")
	}
	replacement := filepath.Join(dir, "replacement")
	if err = os.WriteFile(replacement, []byte("different executable"), 0700); err != nil {
		t.Fatal(err)
	}
	if err = os.Rename(replacement, path); err != nil {
		t.Fatal(err)
	}
	if _, err := io.Copy(input, bytes.NewReader([]byte{1})); err != nil {
		t.Fatal(err)
	}
	if !scanner.Scan() {
		t.Fatal("image helper omitted result")
	}
	got := scanner.Text()
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
	if got != "" {
		t.Fatal("advertised a digest for the replacement pathname")
	}
}
