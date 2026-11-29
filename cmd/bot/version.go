package main

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"runtime"
	"runtime/debug"
	"strings"
)

// buildVersion and buildRevision are injected at build time by scripts/build.sh:
//
//	go build -ldflags "-X main.buildVersion=R97 -X main.buildRevision=<git rev-parse HEAD>"
//
// They are deliberately *not* read from the VERSION file at runtime: a running
// binary must be able to report its own provenance without depending on the
// checkout it happens to be sitting next to.
var (
	buildVersion  = ""
	buildRevision = ""
)

// provenanceFlags maps the accepted self-describing flags to the action taken.
// Only args[1] is inspected; this program has no other options.
const (
	flagVersion = "--version"
	flagHelp    = "--help"
)

// handleProvenanceFlags short-circuits `--version` and `--help` before any
// configuration is loaded, any state file is opened, or any Telegram client is
// constructed.
//
// This matters more than it looks. cmd/bot historically had *no* argument
// parsing at all, so `tg-bot --version` did not print a version — it booted a
// second full bot instance that began consuming getUpdates and competing with
// the production process for updates. One such leftover process was found on
// the production host, alive for 7 days 19 hours, inside a stuck audit script.
//
// Unknown arguments are rejected rather than ignored, so a typo can never
// silently start a competing bot. Returns the process exit code and true when
// the caller should exit immediately.
func handleProvenanceFlags(args []string, stdout, stderr io.Writer) (int, bool) {
	if len(args) < 2 {
		return 0, false
	}
	switch strings.TrimSpace(args[1]) {
	case flagVersion, "-v", "-version", "version":
		printVersion(stdout)
		return 0, true
	case flagHelp, "-h", "-help", "help":
		printUsage(stdout)
		return 0, true
	}
	fmt.Fprintf(stderr, "未知命令行参数: %q\n", args[1])
	fmt.Fprintf(stderr, "本程序除 --version / --help 外不接受任何参数；\n")
	fmt.Fprintf(stderr, "忽略该参数会启动一个与生产实例争抢 Telegram 更新的新机器人，因此此处直接退出。\n")
	fmt.Fprintf(stderr, "用法: tg-bot [--version|--help]\n")
	return 2, true
}

// BuildProvenance is the single source of truth for the binary's self-description.
// Both the human/machine-readable `--version` output and the Control API
// `data.build` object (injected by main.go) are derived from it, so the two can
// never drift apart.
//
// Field semantics match the `--version` lines one-to-one:
//
//	Version/Revision -> version:/revision: (fallback "unknown")
//	Module           -> module: (may be empty; --version omits the line)
//	GoVersion        -> go:
//	Modified         -> raw vcs.modified value ("true"/"false"/"" when unknown)
//	SHA256           -> sha256: digest of the running executable ("" when unhashable)
type BuildProvenance struct {
	Version   string
	Revision  string
	Module    string
	GoVersion string
	Modified  string
	SHA256    string
}

// buildProvenance collects build stamps (ldflags), VCS metadata from the Go
// build info, and the running executable's digest.
func buildProvenance() BuildProvenance {
	version := strings.TrimSpace(buildVersion)
	revision := strings.TrimSpace(buildRevision)
	module, goVersion, modified := "", runtime.Version(), ""

	if info, ok := debug.ReadBuildInfo(); ok {
		if version == "" {
			version = info.Main.Version
		}
		module = info.Main.Path
		if goVersion == "" {
			goVersion = info.GoVersion
		}
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				if revision == "" {
					revision = setting.Value
				}
			case "vcs.modified":
				modified = setting.Value
			}
		}
	}
	if strings.TrimSpace(version) == "" || version == "(devel)" {
		version = "unknown"
	}
	if revision == "" {
		revision = "unknown"
	}
	prov := BuildProvenance{Version: version, Revision: revision, Module: module, GoVersion: goVersion, Modified: modified}
	// A deleted binary (e.g. replaced in place by a deploy) cannot be hashed;
	// leave SHA256 empty and let each consumer decide how to present that.
	if sum, err := selfSHA256(); err == nil {
		prov.SHA256 = sum
	}
	return prov
}

// printVersion writes human-readable and machine-parseable provenance. The
// self SHA-256 makes "does the running binary match the release manifest?" a
// single command, which is exactly the check that was missing when the console
// advertised R94 while running an R96 binary.
func printVersion(w io.Writer) {
	prov := buildProvenance()

	fmt.Fprintf(w, "tg-go-bot %s\n", prov.Version)
	fmt.Fprintf(w, "version:    %s\n", prov.Version)
	fmt.Fprintf(w, "revision:   %s\n", prov.Revision)
	if prov.Module != "" {
		fmt.Fprintf(w, "module:     %s\n", prov.Module)
	}
	fmt.Fprintf(w, "go:         %s\n", prov.GoVersion)
	if prov.Modified != "" {
		fmt.Fprintf(w, "modified:   %s\n", prov.Modified)
	}
	if exe, err := os.Executable(); err == nil {
		fmt.Fprintf(w, "executable: %s\n", exe)
	} else {
		fmt.Fprintf(w, "executable: unavailable (%v)\n", err)
	}
	if prov.SHA256 != "" {
		fmt.Fprintf(w, "sha256:     %s\n", prov.SHA256)
	} else {
		fmt.Fprintf(w, "sha256:     unavailable\n")
	}
}

// selfSHA256 hashes the running executable so the reported digest can be
// compared against a release manifest without shelling out to sha256sum.
func selfSHA256() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	file, err := os.Open(exe)
	if err != nil {
		return "", err
	}
	defer file.Close()

	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		return "", err
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

func printUsage(w io.Writer) {
	fmt.Fprint(w, `tg-go-bot — Telegram 解封助手 + 群管机器人

用法:
  tg-bot                 启动机器人（读取 CONFIG_PATH，默认 /opt/tg-unban-bot/config.json）
  tg-bot --version       打印版本与构建溯源后退出（不加载配置、不连接 Telegram）
  tg-bot --help          打印本帮助后退出

环境变量:
  CONFIG_PATH            配置 JSON 路径（默认 /opt/tg-unban-bot/config.json）

说明:
  除 --version / --help 外，本程序不接受任何命令行参数。
  未识别的参数会直接报错退出，而不是被忽略——忽略它会启动一个
  与生产实例争抢 Telegram getUpdates 的第二实例。
`)
}
