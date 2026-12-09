package g10k

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func newCheck4UpdateRuntime(t *testing.T, releaseHandler http.HandlerFunc) (*Runtime, *httptest.Server) {
	t.Helper()
	ts := httptest.NewServer(releaseHandler)
	t.Cleanup(ts.Close)
	rt := NewRuntime(Options{Check4Update: true, DryRun: true, Quiet: true})
	rt.Config.ForgeBaseURL = ts.URL
	rt.Config.Timeout = 5
	return rt, ts
}

func releaseHandler(body string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v3/releases/") {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(body))
	}
}

func TestQueryForgeReleaseRetractedTrue(t *testing.T) {
	rt, _ := newCheck4UpdateRuntime(t, releaseHandler(`{"version":"1.0.0","deleted_at":"2026-02-01 00:00:00 -0800"}`))
	fm := ForgeModule{name: "ntp", author: "puppetlabs"}

	if !rt.queryForgeReleaseRetracted(fm, "1.0.0") {
		t.Errorf("release with deleted_at set should be reported as retracted")
	}
}

func TestQueryForgeReleaseRetractedFalse(t *testing.T) {
	rt, _ := newCheck4UpdateRuntime(t, releaseHandler(`{"version":"1.0.0","deleted_at":null}`))
	fm := ForgeModule{name: "ntp", author: "puppetlabs"}

	if rt.queryForgeReleaseRetracted(fm, "1.0.0") {
		t.Errorf("release with deleted_at null should not be reported as retracted")
	}
}

func TestQueryForgeReleaseRetractedNotFound(t *testing.T) {
	rt, _ := newCheck4UpdateRuntime(t, func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	fm := ForgeModule{name: "ntp", author: "puppetlabs"}

	if rt.queryForgeReleaseRetracted(fm, "1.0.0") {
		t.Errorf("a 404 from the Forge should not be reported as retracted")
	}
}

func TestIsRetractedForgeReleaseMemoizes(t *testing.T) {
	calls := 0
	rt, _ := newCheck4UpdateRuntime(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		_, _ = w.Write([]byte(`{"version":"1.0.0","deleted_at":"2026-02-01 00:00:00 -0800"}`))
	})
	fm := ForgeModule{name: "ntp", author: "puppetlabs"}

	for i := 0; i < 3; i++ {
		if !rt.isRetractedForgeRelease(fm, "1.0.0") {
			t.Fatalf("expected retracted on call %d", i)
		}
	}
	if calls != 1 {
		t.Errorf("expected 1 Forge call for the same release, got %d", calls)
	}
}

func TestCheck4ForgeUpdateCountsEachKindOnce(t *testing.T) {
	tests := []struct {
		name       string
		body       string
		deprecated bool
		current    string
		latest     string
		wantCount  int
	}{
		{"up to date and active", `{"deleted_at":null}`, false, "1.0.0", "1.0.0", 0},
		{"outdated only", `{"deleted_at":null}`, false, "1.0.0", "2.0.0", 1},
		{"deprecated only", `{"deleted_at":null}`, true, "1.0.0", "1.0.0", 1},
		{"retracted only", `{"deleted_at":"2026-02-01 00:00:00 -0800"}`, false, "1.0.0", "1.0.0", 1},
		{"all three still one module", `{"deleted_at":"2026-02-01 00:00:00 -0800"}`, true, "1.0.0", "2.0.0", 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rt, _ := newCheck4UpdateRuntime(t, releaseHandler(tt.body))
			fm := ForgeModule{name: "ntp", author: "puppetlabs"}
			if tt.deprecated {
				rt.deprecatedForgeModules["puppetlabs-ntp"] = "2026-01-15 00:00:00 -0800"
			}
			rt.check4ForgeUpdate(fm, tt.current, tt.latest)
			if rt.NeedSyncForgeCount != tt.wantCount {
				t.Errorf("NeedSyncForgeCount = %d, want %d", rt.NeedSyncForgeCount, tt.wantCount)
			}
		})
	}
}

func TestCheck4ForgeUpdateReportsDeprecatedOutput(t *testing.T) {
	rt, _ := newCheck4UpdateRuntime(t, releaseHandler(`{"deleted_at":null}`))
	fm := ForgeModule{name: "ntp", author: "puppetlabs"}
	rt.deprecatedForgeModules["puppetlabs-ntp"] = "2026-01-15 00:00:00 -0800"

	out := captureStdout(t, func() { rt.check4ForgeUpdate(fm, "1.0.0", "1.0.0") })

	if !strings.Contains(out, "ATTENTION: Forge module: ntp has been deprecated by its author since 2026-01-15") {
		t.Errorf("deprecated module not reported, output: %q", out)
	}
}

func TestCheck4ForgeUpdateReportsRetractedOutput(t *testing.T) {
	rt, _ := newCheck4UpdateRuntime(t, releaseHandler(`{"deleted_at":"2026-02-01 00:00:00 -0800"}`))
	fm := ForgeModule{name: "ntp", author: "puppetlabs"}

	out := captureStdout(t, func() { rt.check4ForgeUpdate(fm, "1.0.0", "1.0.0") })

	if !strings.Contains(out, "ATTENTION: Forge module: ntp currently deployed: 1.0.0 has been retracted") {
		t.Errorf("retracted release not reported, output: %q", out)
	}
}

func TestParseForgeAPIResultRecordsDeprecatedModule(t *testing.T) {
	rt := NewRuntime(Options{Quiet: true})
	fm := ForgeModule{name: "ntp", author: "puppetlabs"}

	rt.parseForgeAPIResult(deprecatedForgeResponse, fm)

	if _, ok := rt.deprecatedForgeModules["puppetlabs-ntp"]; !ok {
		t.Errorf("deprecated module not recorded in deprecatedForgeModules")
	}
}
