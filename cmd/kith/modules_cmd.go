package main

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/connorhriley/kith/internal/daemon"
	"github.com/connorhriley/kith/internal/install"
	"github.com/connorhriley/kith/internal/moduleapi"
	"github.com/connorhriley/kith/internal/version"
)

func moduleSearchDirs() []string {
	dirs := []string{version.ModulesDir()}
	if exe, err := os.Executable(); err == nil {
		if real, err := filepath.EvalSymlinks(exe); err == nil {
			exe = real
		}
		dirs = append(dirs, filepath.Dir(exe))
	}
	return dirs
}

// tryForwardModule checks installed Kith modules (e.g. kith-fleet) by name or manifest alias
// and execs the module binary transparently with KITH_SOCKET, KITH_BINARY, and KITH_STATE_DIR set.
func tryForwardModule(subcmd string, args []string) (int, bool) {
	low := strings.ToLower(strings.TrimSpace(subcmd))
	if low == "" || strings.HasPrefix(low, "-") {
		return 0, false
	}
	installed := moduleapi.DiscoverInstalledModules(moduleSearchDirs()...)
	var match *moduleapi.InstalledModule
	for i := range installed {
		m := &installed[i]
		if strings.EqualFold(m.Manifest.Name, low) {
			match = m
			break
		}
		for _, alias := range m.Manifest.Aliases {
			if strings.EqualFold(alias, low) {
				match = m
				break
			}
		}
		if match != nil {
			break
		}
	}
	if match == nil {
		// Helpful opt-in hint for known first-party module commands.
		if low == "fleet" || low == "dispatch" {
			fmt.Fprintf(os.Stderr, "kith-fleet is not installed yet.\nInstall it with: kith module install fleet\n")
			return 1, true
		}
		return 0, false
	}

	// Pass the alias as argv[1] when invoked via an alias (e.g. `kith dispatch ...` -> `kith-fleet dispatch ...`).
	var modArgs []string
	if !strings.EqualFold(match.Manifest.Name, low) {
		modArgs = append(modArgs, low)
	}
	modArgs = append(modArgs, args...)

	exe, _ := os.Executable()
	cmd := exec.Command(match.Path, modArgs...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	cmd.Env = append(os.Environ(),
		"KITH_BINARY="+exe,
		"KITH_SOCKET="+version.SocketPath(),
		"KITH_STATE_DIR="+version.StateDir(),
		"KITH_MODULES_DIR="+version.ModulesDir(),
	)
	if err := cmd.Run(); err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			return ee.ExitCode(), true
		}
		fmt.Fprintf(os.Stderr, "kith %s: %v\n", low, err)
		return 1, true
	}
	return 0, true
}

func cmdModule(args []string) int {
	sub := "list"
	var rest []string
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub = args[0]
		rest = args[1:]
	} else {
		rest = args
	}
	switch sub {
	case "list", "ls":
		fs := flag.NewFlagSet("module list", flag.ContinueOnError)
		asJSON := fs.Bool("json", false, "Output JSON")
		sock := fs.String("socket", "", "Daemon socket path")
		if err := parseFlags(fs, rest); err != nil {
			return 2
		}
		installed := moduleapi.DiscoverInstalledModules(moduleSearchDirs()...)
		running := map[string]moduleapi.ModuleRegistration{}
		dc := daemon.NewClient(*sock)
		var live struct {
			Modules []moduleapi.ModuleRegistration `json:"modules"`
		}
		if err := dc.Call("module.list", nil, &live); err == nil {
			for _, m := range live.Modules {
				running[m.Name] = m
			}
		}
		if *asJSON {
			printJSON(map[string]any{
				"installed": installed,
				"running":   live.Modules,
			})
			return 0
		}
		if len(installed) == 0 {
			fmt.Println("No Kith modules installed. Install Kith Fleet with: kith module install fleet")
			return 0
		}
		for _, m := range installed {
			state := "stopped"
			if r, ok := running[m.Manifest.Name]; ok {
				state = fmt.Sprintf("running (pid %d)", r.PID)
			}
			aliasPart := ""
			if len(m.Manifest.Aliases) > 0 {
				aliasPart = "  aliases: " + strings.Join(m.Manifest.Aliases, ", ")
			}
			fmt.Printf("  %-12s  v%-8s  %-18s  %s%s\n", m.Manifest.Name, m.Manifest.Version, state, m.Manifest.Description, aliasPart)
		}
		return 0

	case "install":
		fs := flag.NewFlagSet("module install", flag.ContinueOnError)
		fromPath := fs.String("from", "", "Install module binary from a local path instead of downloading")
		if err := parseFlags(fs, rest); err != nil {
			return 2
		}
		if len(fs.Args()) == 0 {
			fmt.Fprintln(os.Stderr, "Usage: kith module install <name> [--from /path/to/kith-<name>]")
			return 2
		}
		name := strings.ToLower(strings.TrimSpace(fs.Args()[0]))
		if err := installModuleBinary(name, *fromPath); err != nil {
			fmt.Fprintf(os.Stderr, "kith module install %s: %v\n", name, err)
			return 1
		}
		fmt.Printf("Installed kith-%s into %s\n", name, version.ModulesDir())
		return 0

	case "remove", "rm", "uninstall":
		fs := flag.NewFlagSet("module remove", flag.ContinueOnError)
		sock := fs.String("socket", "", "Daemon socket path")
		if err := parseFlags(fs, rest); err != nil {
			return 2
		}
		if len(fs.Args()) == 0 {
			fmt.Fprintln(os.Stderr, "Usage: kith module remove <name>")
			return 2
		}
		name := strings.ToLower(strings.TrimSpace(fs.Args()[0]))
		dest := filepath.Join(version.ModulesDir(), "kith-"+name)
		dc := daemon.NewClient(*sock)
		var ignored map[string]any
		_ = dc.Call("module.unregister", map[string]string{"name": name}, &ignored)
		if name == "fleet" {
			if err := install.StopFleet(); err != nil {
				fmt.Fprintf(os.Stderr, "kith module remove %s: %v\n", name, err)
				return 1
			}
		}
		if err := os.Remove(dest); err != nil && !errors.Is(err, os.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "kith module remove %s: %v\n", name, err)
			return 1
		}
		fmt.Printf("Removed kith-%s\n", name)
		return 0

	default:
		fmt.Fprintf(os.Stderr, "Unknown module subcommand: %s (expected list, install, remove)\n", sub)
		return 2
	}
}

func installModuleBinary(name, localPath string) error {
	if name == "" || strings.ContainsAny(name, `/\.. `) {
		return fmt.Errorf("invalid module name %q", name)
	}
	destDir := version.ModulesDir()
	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	dest := filepath.Join(destDir, "kith-"+name)
	var data []byte
	var err error
	if localPath != "" {
		data, err = os.ReadFile(localPath)
		if err != nil {
			return err
		}
	} else {
		asset := fmt.Sprintf("kith-%s-%s-%s", name, runtime.GOOS, runtime.GOARCH)
		baseURL := fmt.Sprintf("https://github.com/connorhriley/kith/releases/download/v%s", version.Version)
		client := &http.Client{Timeout: 60 * time.Second}
		sumsRaw, err := fetchURL(client, baseURL+"/SHA256SUMS.txt")
		if err != nil {
			return fmt.Errorf("fetch SHA256SUMS.txt: %w", err)
		}
		expected := lookupSHA256(string(sumsRaw), asset)
		if expected == "" {
			return fmt.Errorf("asset %s not found in v%s SHA256SUMS.txt", asset, version.Version)
		}
		fmt.Fprintf(os.Stderr, "[kith] Downloading %s (v%s)...\n", asset, version.Version)
		data, err = fetchURL(client, baseURL+"/"+asset)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		actual := hex.EncodeToString(sum[:])
		if actual != expected {
			return fmt.Errorf("checksum mismatch for %s: expected %s, got %s", asset, expected, actual)
		}
	}
	tmp := fmt.Sprintf("%s.%d.tmp", dest, os.Getpid())
	if err := os.WriteFile(tmp, data, 0o755); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if _, err := moduleapi.ProbeManifest(dest); err != nil {
		return fmt.Errorf("installed binary failed --kith-manifest probe: %w", err)
	}
	return nil
}

func fetchURL(client *http.Client, url string) ([]byte, error) {
	resp, err := client.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d fetching %s", resp.StatusCode, url)
	}
	return io.ReadAll(io.LimitReader(resp.Body, 128*1024*1024))
}

func lookupSHA256(sums, filename string) string {
	for line := range strings.SplitSeq(sums, "\n") {
		fields := strings.Fields(strings.TrimSpace(line))
		if len(fields) >= 2 && filepath.Base(strings.TrimPrefix(fields[1], "*")) == filename {
			return strings.ToLower(fields[0])
		}
	}
	return ""
}
