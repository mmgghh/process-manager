package helper

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestServeRejectsNonRootWithoutVersion(t *testing.T) {
	var stdout, stderr bytes.Buffer
	code := RunCLI(context.Background(), nil, 1000, strings.NewReader(""), &stdout, &stderr, Deps{})
	if code == 0 {
		t.Fatal("non-root serving mode succeeded")
	}
	if stdout.Len() != 0 {
		t.Fatalf("non-root serving mode wrote stdout: %q", stdout.String())
	}
	if stderr.Len() == 0 || !strings.Contains(stderr.String(), "requires root") {
		t.Fatalf("non-root diagnostic = %q", stderr.String())
	}
	// Diagnostics must not echo arguments or environment secrets.
	if strings.Contains(stderr.String(), "HTTP_PROXY") || strings.Contains(stderr.String(), "argv") {
		t.Fatalf("diagnostic leaked environment or arguments: %q", stderr.String())
	}

	stdout.Reset()
	stderr.Reset()
	prepared := false
	code = RunCLI(context.Background(), []string{"--version"}, 1000, strings.NewReader(""), &stdout, &stderr, Deps{
		PrepareServing: func() error {
			prepared = true
			return nil
		},
	})
	if code != 0 {
		t.Fatalf("--version as non-root exit code = %d, stderr=%q", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "process-manager-helper") {
		t.Fatalf("--version output = %q", stdout.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("--version wrote stderr: %q", stderr.String())
	}
	if prepared {
		t.Fatal("--version ran privileged serving setup")
	}
}

func TestVersionRunsBeforePrivilegedSetup(t *testing.T) {
	prepared := false
	var stdout, stderr bytes.Buffer
	code := RunCLI(context.Background(), []string{"--version"}, 0, strings.NewReader(""), &stdout, &stderr, Deps{
		PrepareServing: func() error {
			prepared = true
			return nil
		},
	})
	if code != 0 || !strings.Contains(stdout.String(), "process-manager-helper") {
		t.Fatalf("RunCLI --version = code %d stdout %q stderr %q", code, stdout.String(), stderr.String())
	}
	if prepared {
		t.Fatal("--version invoked serving setup")
	}
}

func TestUnknownArgumentsRejected(t *testing.T) {
	for _, args := range [][]string{{"--unknown"}, {"--version", "extra"}, {"serve"}} {
		var stdout, stderr bytes.Buffer
		prepared := false
		code := RunCLI(context.Background(), args, 0, strings.NewReader(""), &stdout, &stderr, Deps{
			PrepareServing: func() error {
				prepared = true
				return nil
			},
		})
		if code == 0 {
			t.Errorf("args %v accepted", args)
		}
		if stdout.Len() != 0 {
			t.Errorf("args %v wrote stdout %q", args, stdout.String())
		}
		if stderr.Len() == 0 {
			t.Errorf("args %v wrote no diagnostic", args)
		}
		if prepared {
			t.Errorf("args %v ran serving setup", args)
		}
	}
}

func TestServingModeRunsSetupAndEOFExitsCleanly(t *testing.T) {
	prepared := false
	var stdout, stderr bytes.Buffer
	code := RunCLI(context.Background(), nil, 0, strings.NewReader(""), &stdout, &stderr, Deps{
		PrepareServing: func() error {
			prepared = true
			return nil
		},
		ProcRoot: "/proc",
	})
	if code != 0 {
		t.Fatalf("serving mode EOF exit code = %d, stderr=%q", code, stderr.String())
	}
	if !prepared {
		t.Fatal("serving mode did not run setup")
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("serving mode EOF output stdout=%q stderr=%q, want empty", stdout.String(), stderr.String())
	}
}
