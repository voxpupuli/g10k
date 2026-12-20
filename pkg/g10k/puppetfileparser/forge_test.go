package puppetfileparser_test

import (
	"testing"

	"github.com/voxpupuli/g10k/pkg/g10k/puppetfileparser"
)

func TestForgeDirectives(t *testing.T) {
	checkEvents(t, "forge.baseUrl 'https://forge.example'\nforge.baseURL 'other'\nforge.cacheTtl '50m'\nforge.cacheTTL 1h\n", []event{
		{kind: "forge.baseUrl", value: "https://forge.example"},
		{kind: "forge.baseUrl", value: "other"},
		{kind: "forge.cacheTtl", value: "50m", line: "forge.cacheTtl '50m'"},
		{kind: "forge.cacheTtl", value: "1h", line: "forge.cacheTTL 1h"},
	})
}

// r10k's plain `forge` declaration reaches a handler that implements
// ForgeHandler, in any quoting and with a trailing comment, and the
// modules around it still parse.
func TestForgeDeclaration(t *testing.T) {
	for _, line := range []string{
		`forge "https://forgeapi.puppet.com"`,
		`forge 'https://forgeapi.puppet.com'`,
		`forge "https://forgeapi.puppet.com" # with a comment`,
	} {
		checkEvents(t, line+"\nmod 'a/b'\n", []event{
			{kind: "forge", value: "https://forgeapi.puppet.com"},
			{kind: "mod", value: "a/b", line: "mod 'a/b'"},
		})
	}
}

// baseHandler implements Handler but not ForgeHandler, as a handler
// written before the forge declaration was supported does.
type baseHandler struct{ mods []string }

func (h *baseHandler) HandleModuleDir(string) error             { return nil }
func (h *baseHandler) HandleForgeBaseURL(string) error          { return nil }
func (h *baseHandler) HandleForgeCacheTTL(string, string) error { return nil }
func (h *baseHandler) HandleModule(name string, _ []puppetfileparser.Attribute, _ string) error {
	h.mods = append(h.mods, name)
	return nil
}

// For a handler without HandleForge the declaration is accepted and
// ignored, so existing Handler implementations keep working.
func TestForgeDeclarationWithoutForgeHandler(t *testing.T) {
	h := &baseHandler{}
	if err := puppetfileparser.Parse("forge \"https://forgeapi.puppet.com\"\nmod 'a/b'\n", h); err != nil {
		t.Fatal(err)
	}
	if len(h.mods) != 1 || h.mods[0] != "a/b" {
		t.Errorf("mods = %v", h.mods)
	}
}
