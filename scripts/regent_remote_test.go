// Package scripts tests the shell scripts in this folder.
package scripts

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// The fake ssh runs its command in a new bash, like sshd does on the hub. The
// fake regent saves what it gets, so the test sees every argument after both
// shells have read it.
const (
	fakeSSH = `#!/usr/bin/env bash
printf '%s' "$1" > "$OUT/host"
exec bash -c "$2"
`
	fakeRegent = `#!/usr/bin/env bash
printf '%s' "$REGENT_SENDER" > "$OUT/sender"
printf '%s\0' "$@" > "$OUT/args"
printf '%s' "$#" > "$OUT/count"
`
)

// runRemote runs regent-remote with a fake ssh and a fake regent first on the
// PATH. It returns the folder the fakes write to and the output of the script.
//
// The script gets only the variables in env. A BASH_ENV from the machine of
// the developer would run a startup file in every bash, and that file can put
// a real regent or ssh in front of the fakes.
func runRemote(t *testing.T, env []string, args ...string) (out string, output []byte, err error) {
	t.Helper()
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash is not installed")
	}
	bin, out := t.TempDir(), t.TempDir()
	for name, body := range map[string]string{"ssh": fakeSSH, "regent": fakeRegent} {
		if err := os.WriteFile(filepath.Join(bin, name), []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "bash", append([]string{"regent-remote"}, args...)...)
	cmd.Env = append(env, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "OUT="+out)
	output, err = cmd.CombinedOutput()
	return out, output, err
}

func TestRegentRemoteKeepsTheArguments(t *testing.T) {
	args := []string{
		"start", "--host", "personal", "--goal", "the tests pass; rm -rf \"$HOME\"",
		"It's a \"brief\" with $HOME, `ls`, a \\ and\na second line.",
		"",
	}

	out, output, err := runRemote(t, []string{"REGENT_HUB=the-hub", "REGENT_SENDER=a secret with a ' and a $x"}, args...)
	if err != nil {
		t.Fatalf("regent-remote: %v\n%s", err, output)
	}

	read := func(name string) string {
		data, err := os.ReadFile(filepath.Join(out, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if got := read("host"); got != "the-hub" {
		t.Errorf("ssh host = %q, want the-hub", got)
	}
	if got := read("sender"); got != "a secret with a ' and a $x" {
		t.Errorf("REGENT_SENDER on the hub = %q", got)
	}
	got := strings.Split(strings.TrimSuffix(read("args"), "\x00"), "\x00")
	if !slices.Equal(got, args) {
		t.Errorf("arguments on the hub:\n got %q\nwant %q", got, args)
	}
}

// printf with no arguments still prints its format once, which made one empty
// argument on the hub.
func TestRegentRemoteWithNoArguments(t *testing.T) {
	out, output, err := runRemote(t, []string{"REGENT_SENDER=a-secret"})
	if err != nil {
		t.Fatalf("regent-remote: %v\n%s", err, output)
	}
	count, err := os.ReadFile(filepath.Join(out, "count"))
	if err != nil {
		t.Fatal(err)
	}
	if string(count) != "0" {
		t.Errorf("regent on the hub got %s arguments, want 0", count)
	}
}

func TestRegentRemoteNeedsASender(t *testing.T) {
	out, output, err := runRemote(t, nil, "ls")

	if err == nil || !strings.Contains(string(output), "REGENT_SENDER is not set") {
		t.Errorf("err = %v, output %q, want a refusal", err, output)
	}
	if _, err := os.Stat(filepath.Join(out, "host")); err == nil {
		t.Error("the script ran ssh without a sender")
	}
}
