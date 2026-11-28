package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"strings"
	"testing"

	"tg-go-bot/internal/controlapi"
)

// withBuildStamp temporarily sets the ldflags-injected variables.
func withBuildStamp(t *testing.T, version, revision string) {
	t.Helper()
	prevVersion, prevRevision := buildVersion, buildRevision
	buildVersion, buildRevision = version, revision
	t.Cleanup(func() { buildVersion, buildRevision = prevVersion, prevRevision })
}

func TestHandleProvenanceFlagsVersion(t *testing.T) {
	// Every accepted spelling must short-circuit the process.
	for _, arg := range []string{"--version", "-v", "-version", "version"} {
		t.Run(arg, func(t *testing.T) {
			withBuildStamp(t, "R97", "deadbeef")
			var stdout, stderr bytes.Buffer

			code, done := handleProvenanceFlags([]string{"tg-bot", arg}, &stdout, &stderr)

			if !done {
				t.Fatalf("%s must terminate the process, got done=false", arg)
			}
			if code != 0 {
				t.Fatalf("%s exit code = %d, want 0 (stderr=%q)", arg, code, stderr.String())
			}
			if !strings.Contains(stdout.String(), "R97") {
				t.Fatalf("%s output missing injected version:\n%s", arg, stdout.String())
			}
			if stderr.Len() != 0 {
				t.Fatalf("%s wrote to stderr: %q", arg, stderr.String())
			}
		})
	}
}

func TestHandleProvenanceFlagsHelp(t *testing.T) {
	for _, arg := range []string{"--help", "-h", "-help", "help"} {
		t.Run(arg, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code, done := handleProvenanceFlags([]string{"tg-bot", arg}, &stdout, &stderr)

			if !done || code != 0 {
				t.Fatalf("%s: done=%v code=%d, want true/0", arg, done, code)
			}
			if !strings.Contains(stdout.String(), "用法") {
				t.Fatalf("%s usage output missing:\n%s", arg, stdout.String())
			}
		})
	}
}

// TestHandleProvenanceFlagsNoArgsStartsBot is the counterpart guard: with no
// arguments the bot must proceed to normal startup, so done must stay false.
func TestHandleProvenanceFlagsNoArgsStartsBot(t *testing.T) {
	var stdout, stderr bytes.Buffer

	if code, done := handleProvenanceFlags([]string{"tg-bot"}, &stdout, &stderr); done {
		t.Fatalf("no-arg invocation must start the bot, got done=true code=%d", code)
	}
	if stdout.Len() != 0 || stderr.Len() != 0 {
		t.Fatalf("no-arg invocation produced output: %q %q", stdout.String(), stderr.String())
	}
}

// TestUnknownArgumentsFailClosed is the regression test for the production
// incident this change fixes: before it, *any* argument was ignored and the
// process started a full second bot instance. Unknown arguments must now stop
// the process instead.
func TestUnknownArgumentsFailClosed(t *testing.T) {
	for _, arg := range []string{"--dry-run", "--verison", "--version=1", "-x", "start", "extra"} {
		t.Run(arg, func(t *testing.T) {
			var stdout, stderr bytes.Buffer

			code, done := handleProvenanceFlags([]string{"tg-bot", arg}, &stdout, &stderr)

			if !done {
				t.Fatalf("unknown arg %q must NOT fall through to bot startup", arg)
			}
			if code != 2 {
				t.Fatalf("unknown arg %q exit code = %d, want 2", arg, code)
			}
			if !strings.Contains(stderr.String(), "未知命令行参数") {
				t.Fatalf("unknown arg %q stderr = %q", arg, stderr.String())
			}
			if stdout.Len() != 0 {
				t.Fatalf("unknown arg %q wrote to stdout: %q", arg, stdout.String())
			}
		})
	}
}

// TestProvenanceFlagsIgnoreEnvironmentConfigPath pins the property that made
// `--version` dangerous: it must never depend on configuration being loadable.
// With CONFIG_PATH pointing at a missing file, --version still succeeds — which
// is exactly the canary scripts/build.sh asserts after every build.
func TestProvenanceFlagsIgnoreEnvironmentConfigPath(t *testing.T) {
	t.Setenv("CONFIG_PATH", "/nonexistent/tg-go-bot-unit-test.json")
	withBuildStamp(t, "R97", "deadbeef")

	var stdout, stderr bytes.Buffer
	code, done := handleProvenanceFlags([]string{"tg-bot", "--version"}, &stdout, &stderr)

	if !done || code != 0 {
		t.Fatalf("--version with missing CONFIG_PATH: done=%v code=%d stderr=%q", done, code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "version:    R97") {
		t.Fatalf("unexpected version output:\n%s", stdout.String())
	}
}

func TestPrintVersionFields(t *testing.T) {
	withBuildStamp(t, "R97", "0123456789abcdef0123456789abcdef01234567")

	var out bytes.Buffer
	printVersion(&out)
	got := out.String()

	for _, want := range []string{
		"tg-go-bot R97",
		"version:    R97",
		"revision:   0123456789abcdef0123456789abcdef01234567",
		"module:     tg-go-bot",
		"go:         go",
		"executable: ",
		"sha256:     ",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("printVersion output missing %q:\n%s", want, got)
		}
	}
}

// TestPrintVersionFallsBackWithoutInjectedStamp ensures a plain `go build`
// (no ldflags) still reports something usable instead of an empty field.
func TestPrintVersionFallsBackWithoutInjectedStamp(t *testing.T) {
	withBuildStamp(t, "", "")

	var out bytes.Buffer
	printVersion(&out)
	got := out.String()

	if strings.Contains(got, "version:    \n") || strings.Contains(got, "revision:   \n") {
		t.Fatalf("empty version/revision field:\n%s", got)
	}
	if !strings.Contains(got, "revision:   unknown") {
		t.Fatalf("expected revision fallback to unknown:\n%s", got)
	}
}

// TestSelfSHA256MatchesOwnBinary proves the reported digest is the digest of
// the file actually running, which is what makes manifest comparison possible.
func TestSelfSHA256MatchesOwnBinary(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatalf("os.Executable: %v", err)
	}
	file, err := os.Open(exe)
	if err != nil {
		t.Fatalf("open %s: %v", exe, err)
	}
	defer file.Close()

	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		t.Fatalf("hash %s: %v", exe, err)
	}
	want := hex.EncodeToString(digest.Sum(nil))

	got, err := selfSHA256()
	if err != nil {
		t.Fatalf("selfSHA256: %v", err)
	}
	if got != want {
		t.Fatalf("selfSHA256 = %s, want %s", got, want)
	}
	if len(got) != 64 {
		t.Fatalf("selfSHA256 length = %d, want 64", len(got))
	}
}

// TestVersionOutputIsSingleValued keeps the output machine-parseable: a deploy
// script must be able to read `version:` and `sha256:` unambiguously.
func TestVersionOutputIsSingleValued(t *testing.T) {
	withBuildStamp(t, "R97", "deadbeef")

	var out bytes.Buffer
	printVersion(&out)

	for _, key := range []string{"version:", "revision:", "sha256:"} {
		if n := strings.Count(out.String(), "\n"+key); n != 1 {
			t.Errorf("key %q appears %d times (want exactly 1):\n%s", key, n, out.String())
		}
	}
}

// R116：Control API 的 data.build 与 `--version` 必须同源——两者都取自
// buildProvenance()，因此 version/revision/sha256/go/module 逐项一致。
func TestBuildProvenanceMatchesVersionOutput(t *testing.T) {
	withBuildStamp(t, "R116", "0123456789abcdef0123456789abcdef01234567")

	var out bytes.Buffer
	printVersion(&out)
	fields := map[string]string{}
	for _, line := range strings.Split(out.String(), "\n") {
		key, value, found := strings.Cut(line, ":")
		if !found {
			continue
		}
		fields[strings.TrimSpace(key)] = strings.TrimSpace(value)
	}

	prov := buildProvenance()
	if fields["version"] != prov.Version {
		t.Fatalf("version 不一致: --version=%q buildProvenance=%q", fields["version"], prov.Version)
	}
	if fields["revision"] != prov.Revision {
		t.Fatalf("revision 不一致: --version=%q buildProvenance=%q", fields["revision"], prov.Revision)
	}
	if fields["sha256"] != prov.SHA256 {
		t.Fatalf("sha256 不一致: --version=%q buildProvenance=%q", fields["sha256"], prov.SHA256)
	}
	if fields["go"] != prov.GoVersion {
		t.Fatalf("go 版本不一致: --version=%q buildProvenance=%q", fields["go"], prov.GoVersion)
	}
	if prov.Module != "" && fields["module"] != prov.Module {
		t.Fatalf("module 不一致: --version=%q buildProvenance=%q", fields["module"], prov.Module)
	}
	if prov.Modified != "" && fields["modified"] != prov.Modified {
		t.Fatalf("modified 不一致: --version=%q buildProvenance=%q", fields["modified"], prov.Modified)
	}
	if len(prov.SHA256) != 64 {
		t.Fatalf("buildProvenance 的 sha256 应为 64 位十六进制: %q", prov.SHA256)
	}

	// main.go 注入 Control API 时使用的映射（版本/revision/sha256 必须原样透传）。
	info := controlapi.BuildInfo{
		Version: prov.Version, Revision: prov.Revision, SHA256: prov.SHA256,
		GoVersion: prov.GoVersion, Modified: prov.Modified == "true", Module: prov.Module,
	}
	if info.Version != fields["version"] || info.Revision != fields["revision"] || info.SHA256 != fields["sha256"] {
		t.Fatalf("注入映射与 --version 不一致: %+v vs %+v", info, fields)
	}
}
