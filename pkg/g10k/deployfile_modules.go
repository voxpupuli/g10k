package g10k

import (
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// Deploy states of a module, see DeployModule.State.
const (
	DeployStateDeployed = "deployed"
	DeployStateOutdated = "outdated"
	DeployStateMissing  = "missing"
	DeployStateLocal    = "local"
)

// Deploy module types, see DeployModule.Type.
const (
	DeployTypeForge   = "forge"
	DeployTypeGit     = "git"
	DeployTypeTarball = "tarball"
)

// DeployModule is one module declared in a Puppetfile and what was found on disk.
// It is written into the modules array of .g10k-deploy.json when the
// -report-modules parameter or the report_modules config setting is used.
// Fields not relevant for the module Type are omitted.
type DeployModule struct {
	Name  string `json:"name"`
	Type  string `json:"type"`
	Path  string `json:"path"`
	State string `json:"state"`
	// forge
	Author          string `json:"author,omitempty"`
	DeclaredVersion string `json:"declared_version,omitempty"`
	DeployedVersion string `json:"deployed_version,omitempty"`
	LatestVersion   string `json:"latest_version,omitempty"`
	// git
	URL string `json:"url,omitempty"`
	// Ref is the branch, tag or commit g10k really deployed. With :control_branch and :default_branch
	// this is the default branch when the control branch does not exist in the module repository.
	Ref    string `json:"ref,omitempty"`
	Commit string `json:"commit,omitempty"`
	// tarball
	Source     string `json:"source,omitempty"`
	GitHubRepo string `json:"github_repo,omitempty"`
	Version    string `json:"version,omitempty"`
	Checksum   string `json:"checksum,omitempty"`
}

// collectDeployModules inspects the deployed state of every module declared in
// the Puppetfile of the given environment. It returns nil unless the per-module
// deploy details are enabled, see reportModules().
// With -module only the matching module is collected.
func (rt *Runtime) collectDeployModules(pf Puppetfile) []DeployModule {
	if !rt.reportModules() {
		return nil
	}
	// in -puppetfile mode g10k works relative to the current directory
	basedir := ""
	if !rt.PFMode {
		basedir = normalizeDir(pf.workDir)
	}
	var modules []DeployModule
	for name, gm := range pf.gitModules {
		if rt.Module != "" && rt.Module != name {
			continue
		}
		modules = append(modules, rt.buildDeployGitModule(name, gm, pf, basedir))
	}
	for name, fm := range pf.forgeModules {
		if rt.Module != "" && rt.Module != name {
			continue
		}
		modules = append(modules, rt.buildDeployForgeModule(fm, pf.workDir))
	}
	for name, tm := range pf.tarballModules {
		if rt.Module != "" && rt.Module != name {
			continue
		}
		modules = append(modules, buildDeployTarballModule(name, tm, pf.workDir))
	}
	sort.Slice(modules, func(i, j int) bool {
		if modules[i].Type != modules[j].Type {
			return modules[i].Type < modules[j].Type
		}
		return modules[i].Name < modules[j].Name
	})
	return modules
}

func (rt *Runtime) buildDeployGitModule(name string, gm GitModule, pf Puppetfile, basedir string) DeployModule {
	// same target directory as in resolvePuppetfile()
	targetDir := normalizeDir(filepath.Join(normalizeDir(filepath.Join(pf.workDir, gm.moduleDir)), name))
	if len(gm.installPath) > 0 {
		targetDir = normalizeDir(filepath.Join(basedir, normalizeDir(gm.installPath), name))
	}
	rm := DeployModule{Name: name, Type: DeployTypeGit, Path: absPath(targetDir), URL: redactURL(gm.git)}
	switch {
	case gm.local:
		rm.State = DeployStateLocal
		if !isDir(targetDir) {
			rm.State = DeployStateMissing
		}
	case !isDir(targetDir):
		rm.State = DeployStateMissing
	default:
		rm.State = DeployStateDeployed
		rm.Ref = rt.resolvedGitRef(targetDir)
		// .latest_commit is not written when the module is a git clone (clone_git_modules)
		if content, err := os.ReadFile(filepath.Join(targetDir, ".latest_commit")); err == nil {
			rm.Commit = strings.TrimSpace(string(content))
		}
	}
	return rm
}

// recordResolvedGitRef remembers which branch, tag or commit was really deployed into targetDir.
// It does nothing unless the per-module deploy details are enabled.
func (rt *Runtime) recordResolvedGitRef(targetDir string, ref string) {
	if !rt.reportModules() {
		return
	}
	rt.Mutex.Lock()
	defer rt.Mutex.Unlock()
	if rt.resolvedGitRefs == nil {
		rt.resolvedGitRefs = make(map[string]string)
	}
	rt.resolvedGitRefs[absPath(targetDir)] = ref
}

func (rt *Runtime) resolvedGitRef(targetDir string) string {
	rt.Mutex.Lock()
	defer rt.Mutex.Unlock()
	return rt.resolvedGitRefs[absPath(targetDir)]
}

func (rt *Runtime) buildDeployForgeModule(fm ForgeModule, workDir string) DeployModule {
	targetDir := normalizeDir(filepath.Join(normalizeDir(filepath.Join(workDir, fm.moduleDir)), fm.name))
	rm := DeployModule{
		Name:            fm.name,
		Type:            DeployTypeForge,
		Path:            absPath(targetDir),
		Author:          fm.author,
		DeclaredVersion: fm.version,
	}
	rt.LatestForgeModules.RLock()
	rm.LatestVersion = rt.LatestForgeModules.m[fm.author+"-"+fm.name]
	rt.LatestForgeModules.RUnlock()

	metadataFile := filepath.Join(targetDir, "metadata.json")
	if !fileExists(metadataFile) {
		rm.State = DeployStateMissing
		return rm
	}
	rm.DeployedVersion = rt.readModuleMetadata(metadataFile).version
	rm.State = DeployStateDeployed
	// version the module is expected to have: the pinned one, or the latest known one for "latest".
	// "present" accepts any installed version.
	expected := fm.version
	switch expected {
	case "present":
		expected = ""
	case "latest":
		expected = rm.LatestVersion
	}
	if expected != "" && expected != rm.DeployedVersion {
		rm.State = DeployStateOutdated
	}
	return rm
}

func buildDeployTarballModule(name string, tm TarballModule, workDir string) DeployModule {
	targetDir := filepath.Join(workDir, tm.moduleDir, name)
	rm := DeployModule{
		Name:       name,
		Type:       DeployTypeTarball,
		Path:       absPath(targetDir),
		Source:     redactURL(tm.downloadURL()),
		GitHubRepo: tm.githubRepo,
		Version:    tm.version,
		Checksum:   tm.checksum,
		State:      DeployStateDeployed,
	}
	if !isDir(targetDir) {
		rm.State = DeployStateMissing
	}
	return rm
}

// redactURL removes credentials (password of the user info and query string) from a URL,
// so the deploy file can be shared without leaking secrets. Anything that is not a URL with a
// scheme, like local paths or scp-like git remotes (git@host:path), is returned unchanged.
func redactURL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return raw
	}
	if _, hasPassword := u.User.Password(); hasPassword {
		u.User = url.UserPassword(u.User.Username(), "REDACTED")
	}
	if u.RawQuery != "" {
		u.RawQuery = "REDACTED"
	}
	return u.String()
}

// absPath returns the absolute form of path, or path itself if that fails.
func absPath(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		return abs
	}
	return path
}
