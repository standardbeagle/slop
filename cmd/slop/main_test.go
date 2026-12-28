package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestMain makes the test binary the slop command when slopCmd starts it.
func TestMain(m *testing.M) {
	if os.Getenv("SLOP_TEST_MAIN") == "1" {
		main()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func slopCmd(t *testing.T, args ...string) (stdout, stderr string, err error) {
	t.Helper()
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), "SLOP_TEST_MAIN=1")
	var out, errOut strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errOut
	err = cmd.Run()
	return out.String(), errOut.String(), err
}

func writeScript(t *testing.T, src string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "script.slop")
	require.NoError(t, os.WriteFile(path, []byte(src), 0o600))
	return path
}

func TestNULByteIsAnError(t *testing.T) {
	for name, src := range map[string]string{
		"in the code":                  "emit(1)\nemit(2)\x00\nemit(3)\n",
		"in a string":                  "emit(1)\nemit(\"a\x00b\")\n",
		"in a comment":                 "emit(1)\n# a\x00b\nemit(2)\n",
		"in a comment at a line's end": "emit(1)\nemit(2) # a\x00b\nemit(3)\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeScript(t, src)
			stdout, stderr, err := slopCmd(t, "run", path)
			require.Error(t, err)
			assert.Empty(t, stdout)
			assert.Regexp(t, `parse error at 2:\d+: a script cannot contain a NUL byte`, stderr)

			stdout, _, err = slopCmd(t, "check", path)
			require.Error(t, err)
			assert.Regexp(t, `parse error at 2:\d+: a script cannot contain a NUL byte`, stdout)
		})
	}
}
