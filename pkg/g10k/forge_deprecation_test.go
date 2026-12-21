package g10k

import (
	"io"
	"os"
	"strings"
	"testing"

	"github.com/fatih/color"
)

const deprecatedForgeResponse = `{
  "name": "ntp",
  "owner": {"username": "puppetlabs"},
  "current_release": {"version": "9.0.0", "file_md5": "abc", "file_size": 1},
  "deprecated_at": "2026-01-15T00:00:00-08:00",
  "superseded_by": {"slug": "puppetlabs-chrony"}
}`

const activeForgeResponse = `{
  "name": "ntp",
  "owner": {"username": "puppetlabs"},
  "current_release": {"version": "9.0.0", "file_md5": "abc", "file_size": 1},
  "deprecated_at": null,
  "superseded_by": null
}`

func captureStdout(t *testing.T, f func()) string {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatalf("os.Pipe() failed: %v", err)
	}
	orig := os.Stdout
	origColor := color.Output
	os.Stdout = w
	color.Output = w
	defer func() {
		os.Stdout = orig
		color.Output = origColor
	}()

	done := make(chan string)
	go func() {
		out, _ := io.ReadAll(r)
		done <- string(out)
	}()
	f()
	_ = w.Close()
	return <-done
}

func TestParseForgeAPIResultBuffersDeprecationNotice(t *testing.T) {
	rt := NewRuntime(Options{Quiet: true})
	fm := ForgeModule{name: "ntp", author: "puppetlabs"}

	rt.parseForgeAPIResult(deprecatedForgeResponse, fm)

	if !strings.Contains(rt.forgeModuleDeprecationNotice, "WARN: Forge module puppetlabs-ntp has been deprecated") {
		t.Errorf("deprecation notice not buffered, got: %q", rt.forgeModuleDeprecationNotice)
	}
	if !strings.Contains(rt.forgeModuleDeprecationNotice, "puppetlabs-chrony") {
		t.Errorf("successor module missing from notice, got: %q", rt.forgeModuleDeprecationNotice)
	}
}

func TestParseForgeAPIResultActiveModuleNoNotice(t *testing.T) {
	rt := NewRuntime(Options{Quiet: true})
	fm := ForgeModule{name: "ntp", author: "puppetlabs"}

	rt.parseForgeAPIResult(activeForgeResponse, fm)

	if rt.forgeModuleDeprecationNotice != "" {
		t.Errorf("unexpected deprecation notice for active module: %q", rt.forgeModuleDeprecationNotice)
	}
}

func TestPrintForgeModuleDeprecationNoticeCheck4Update(t *testing.T) {
	rt := NewRuntime(Options{Check4Update: true, DryRun: true})
	fm := ForgeModule{name: "ntp", author: "puppetlabs"}
	rt.parseForgeAPIResult(deprecatedForgeResponse, fm)

	out := captureStdout(t, rt.printForgeModuleDeprecationNotice)

	if !strings.Contains(out, "puppetlabs-ntp has been deprecated") {
		t.Errorf("check4update did not report deprecated module, output: %q", out)
	}
}

func TestPrintForgeModuleDeprecationNoticeQuiet(t *testing.T) {
	rt := NewRuntime(Options{Check4Update: true, Quiet: true})
	rt.forgeModuleDeprecationNotice = "WARN: Forge module puppetlabs-ntp has been deprecated\n"

	out := captureStdout(t, rt.printForgeModuleDeprecationNotice)

	if out != "" {
		t.Errorf("quiet mode should suppress deprecation notice, output: %q", out)
	}
}
