package g10k

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Enum for LogLevel
// TODO: Unused right now.
type LogLevel string

const (
	DebugLevel   LogLevel = "debug"
	VerboseLevel LogLevel = "verbose"
	InfoLevel    LogLevel = "info"
	QuietLevel   LogLevel = "quiet"
)

// Options is the immutable, caller-supplied configuration for a run.
// All fields correspond 1:1 to the former CLI flags.
type Options struct {
	// mode
	ConfigFile string
	PFMode     bool
	PFLocation string
	// filters
	Branch      string // former branchParam
	Environment string // former environmentParam
	Module      string // former moduleParam
	OutputName  string // former outputNameParam
	ModuleDir   string // former moduleDirParam
	CacheDir    string // former cacheDirParam
	Tags        bool
	// behaviour toggles
	Force                       bool
	DryRun                      bool
	Validate                    bool
	Check4Update                bool
	CheckSum                    bool
	CloneGit                    bool
	UseMove                     bool
	UseCacheFallback            bool
	RetryGitCommands            bool
	GitObjectSyntaxNotSupported bool
	// ExtractUmask is the raw octal umask string passed via the -extractumask flag.
	// An empty string means "no forced umask" and lets extracted modes pass through unchanged.
	ExtractUmask string
	// verbosity
	Debug   bool
	Verbose bool
	Info    bool
	Quiet   bool
	// workers
	MaxWorker        int
	MaxExtractWorker int
	// build metadata (set by cmd/g10k via NewOptionsWithBuild)
	BuildVersion string
	BuildTime    string
}

// Runtime holds all the mutable state run touches.
// Construct one per invocation with NewRuntime(opts).
type Runtime struct {
	Options
	Config        ConfigSettings
	tarballClient *http.Client
	Mutex         sync.Mutex
	empty         struct{}

	SyncGitCount         int
	SyncForgeCount       int
	SyncTarballCount     int
	NeedSyncGitCount     int
	NeedSyncForgeCount   int
	NeedSyncTarballCount int
	NeedSyncDirs         []string
	NeedSyncEnvs         map[string]struct{}
	// latestGitUpgradeSeen deduplicates the -check4update tag-upgrade report so a
	// module that resolves into several Puppet environments is only reported once.
	latestGitUpgradeSeen map[string]bool

	StartTime             time.Time
	SyncGitTime           float64
	SyncForgeTime         float64
	IoGitTime             float64
	IoForgeTime           float64
	ForgeJSONParseTime    float64
	metadataJSONParseTime float64

	UniqueForgeModules           map[string]ForgeModule
	LatestForgeModules           *LatestForgeModules
	forgeModuleDeprecationNotice string
	deprecatedForgeModules       map[string]string
	retractedForgeReleases       map[string]bool
	ValidationMessages           []string
}

// NewRuntime takes in an Options struct and returns a
// new pointer to a Runtime struct.
func NewRuntime(opts Options) *Runtime {
	return &Runtime{
		Options:                opts,
		NeedSyncEnvs:           make(map[string]struct{}),
		UniqueForgeModules:     make(map[string]ForgeModule),
		LatestForgeModules:     &LatestForgeModules{m: make(map[string]string)},
		deprecatedForgeModules: make(map[string]string),
		retractedForgeReleases: make(map[string]bool),
		latestGitUpgradeSeen:   make(map[string]bool),
		StartTime:              time.Now(),
	}
}

// LatestForgeModules contains a map of unique Forge modules
// that should be the latest versions of them
type LatestForgeModules struct {
	sync.RWMutex
	m map[string]string
}

// ConfigSettings contains the key value pairs from the g10k config file
type ConfigSettings struct {
	CacheDir                    string `yaml:"cachedir"`
	ForgeCacheDir               string
	ModulesCacheDir             string
	EnvCacheDir                 string
	Git                         Git
	Sources                     map[string]Source
	Timeout                     int            `yaml:"timeout"`
	IgnoreUnreachableModules    bool           `yaml:"ignore_unreachable_modules"`
	Maxworker                   int            `yaml:"maxworker"`
	MaxExtractworker            int            `yaml:"maxextractworker"`
	UseCacheFallback            bool           `yaml:"use_cache_fallback"`
	RetryGitCommands            bool           `yaml:"retry_git_commands"`
	GitObjectSyntaxNotSupported bool           `yaml:"git_object_syntax_not_supported"`
	PostRunCommand              []string       `yaml:"postrun"`
	Deploy                      DeploySettings `yaml:"deploy"`
	PurgeLevels                 []string       `yaml:"purge_levels"`
	PurgeAllowList              []string       `yaml:"purge_allowlist"`
	DeploymentPurgeAllowList    []string       `yaml:"deployment_purge_allowlist"`
	WriteLock                   string         `yaml:"write_lock"`
	GenerateTypes               bool           `yaml:"generate_types"`
	PuppetPath                  string         `yaml:"puppet_path"`
	PuppetConf                  string         `yaml:"puppet_conf"`
	PurgeSkiplist               []string       `yaml:"purge_skiplist"`
	CloneGitModules             bool           `yaml:"clone_git_modules"`
	ForgeBaseURL                string         `yaml:"forge_base_url"`
	ForgeCacheTTLString         string         `yaml:"forge_cache_ttl"`
	ForgeCacheTTL               time.Duration
	// ExtractUmask is the parsed integer mask from deploy.extract_umask; 0 means no umask is applied.
	ExtractUmask int
}

// DeploySettings is a struct for settings for controlling how g10k deploys behave.
// Trying to emulate r10k https://github.com/puppetlabs/r10k/blob/master/doc/dynamic-environments/configuration.mkd#deploy
type DeploySettings struct {
	PurgeLevels              []string `yaml:"purge_levels"`
	PurgeAllowList           []string `yaml:"purge_allowlist"`
	DeploymentPurgeAllowList []string `yaml:"deployment_purge_allowlist"`
	WriteLock                string   `yaml:"write_lock"`
	GenerateTypes            bool     `yaml:"generate_types"`
	PuppetPath               string   `yaml:"puppet_path"`
	PuppetConf               string   `yaml:"puppet_conf"`
	PurgeSkiplist            []string `yaml:"purge_skiplist"`
	ExtractUmaskString       string   `yaml:"extract_umask"`
}

// Forge is a simple struct that contains the base URL of
// the Forge that g10k should use. Defaults to: https://forgeapi.puppet.com
type Forge struct {
	Baseurl string `yaml:"baseurl"`
}

// Git is a simple struct that contains the optional SSH private key to
// use for authentication
type Git struct {
	privateKey string `yaml:"private_key"`
}

// Source contains basic information about a Puppet environment repository
type Source struct {
	Remote                      string
	Basedir                     string
	Prefix                      string
	PrivateKey                  string `yaml:"private_key"`
	ForceForgeVersions          bool   `yaml:"force_forge_versions"`
	WarnMissingBranch           bool   `yaml:"warn_if_branch_is_missing"`
	ErrorMissingBranch          bool   `yaml:"error_if_branch_is_missing"`
	ExitIfUnreachable           bool   `yaml:"exit_if_unreachable"`
	AutoCorrectEnvironmentNames string `yaml:"invalid_branches"`
	FilterCommand               string `yaml:"filter_command"`
	FilterRegex                 string `yaml:"filter_regex"`
	StripComponent              string `yaml:"strip_component"`
}

// Puppetfile contains the key value pairs from the Puppetfile
type Puppetfile struct {
	forgeBaseURL      string
	forgeCacheTTL     time.Duration
	forgeModules      map[string]ForgeModule
	gitModules        map[string]GitModule
	tarballModules    map[string]TarballModule
	privateKey        string
	source            string
	sourceBranch      string
	workDir           string
	gitDir            string
	gitURL            string
	moduleDirs        []string
	controlRepoBranch string
}

// ForgeModule contains information (Version, Name, Author, md5 checksum, file size of the tar.gz archive, Forge BaseURL if custom) about a Puppetlabs Forge module
type ForgeModule struct {
	version      string
	name         string
	author       string
	md5sum       string
	fileSize     int64
	baseURL      string
	cacheTTL     time.Duration
	sha256sum    string
	moduleDir    string
	sourceBranch string
}

// GitModule contains information about a Git Puppet module
type GitModule struct {
	privateKey        string
	git               string
	branch            string
	tag               string
	commit            string
	ref               string
	tree              string
	link              bool
	ignoreUnreachable bool
	fallback          []string
	installPath       string
	local             bool
	moduleDir         string
	useSSHAgent       bool
}

// hasExplicitRef reports whether an explicit branch, commit, tag, or ref was set on the module.
func (gm GitModule) hasExplicitRef() bool {
	return len(gm.branch) > 0 || len(gm.commit) > 0 || len(gm.tag) > 0 || len(gm.ref) > 0
}

// TarballModule contains the source and deployment settings of an archive module.
type TarballModule struct {
	name            string
	source          string
	checksum        string
	githubRepo      string
	version         string
	moduleDir       string
	stripComponents int
}

// ForgeResult is returned by queryForgeAPI and contains if and which version of the Puppetlabs Forge module needs to be downloaded
type ForgeResult struct {
	needToGet     bool
	versionNumber string
	md5sum        string
	fileSize      int64
}

// ExecResult contains the exit code and output of an external command (e.g. git)
type ExecResult struct {
	returnCode int
	output     string
}

// DeployResult contains information about the Puppet environment which was deployed by g10k and tries to emulate the .r10k-deploy.json
type DeployResult struct {
	Name               string    `json:"name"`
	Signature          string    `json:"signature"`
	StartedAt          time.Time `json:"started_at"`
	FinishedAt         time.Time `json:"finished_at"`
	DeploySuccess      bool      `json:"deploy_success"`
	PuppetfileChecksum string    `json:"puppetfile_checksum"`
	GitDir             string    `json:"git_dir"`
	GitURL             string    `json:"git_url"`
}

func Run(opts Options) (int, error) {
	if opts.Check4Update {
		opts.DryRun = true
	}

	if _, err := exec.LookPath("git"); err != nil {
		return 1, fmt.Errorf("could not find `git` executable in PATH")
	}

	rt := NewRuntime(opts)

	if opts.ConfigFile != "" {
		if opts.UseMove {
			return 1, fmt.Errorf("error: -usemove is only allowed in puppetfile mode")
		}
		if opts.PFMode {
			return 1, fmt.Errorf("error: -puppetfile parameter not allowed with -config parameter")
		}
		if opts.OutputName != "" && opts.Branch == "" {
			return 1, fmt.Errorf("error: -outputname specified without a branch")
		}
		if opts.UseCacheFallback {
			rt.Config.UseCacheFallback = true
		}

		cfg, err := rt.readConfigfile(opts.ConfigFile)
		if err != nil {
			return 1, err
		}
		rt.Config = cfg
		rt.checkDirAndCreate(rt.Config.CacheDir, "cachedir configured value")
		target := opts.ConfigFile
		if opts.Branch != "" {
			if err := rt.resolvePuppetEnvironment(rt.Tags, rt.OutputName); err != nil {
				return 1, err
			}
			target += " with branch " + opts.Branch
		} else {
			if err := rt.resolvePuppetEnvironment(rt.Tags, ""); err != nil {
				return 1, err
			}
		}
		return rt.finish(target)
	}
	if opts.PFMode {
		rt.Debugf("Trying to use as Puppetfile: " + rt.PFLocation)
		sm := make(map[string]Source)
		sm["cmdlineparam"] = Source{Basedir: "./"}
		cachebase, err := os.UserCacheDir()
		if err != nil {
			cachebase = "/tmp"
		}
		cachedir := filepath.Join(cachebase, "g10k")
		if len(os.Getenv("g10k_cachedir")) > 0 {
			cachedir = os.Getenv("g10k_cachedir")
			cachedir = rt.checkDirAndCreate(cachedir, "cachedir environment variable g10k_cachedir")
			rt.Debugf("Found environment variable g10k_cachedir set to: " + cachedir)
		} else if len(rt.CacheDir) > 0 {
			rt.Debugf("Using -cachedir parameter set to : " + rt.CacheDir)
			cachedir = rt.checkDirAndCreate(rt.CacheDir, "cachedir CLI param")
		} else {
			cachedir = rt.checkDirAndCreate(cachedir, "cachedir default value")
		}
		forgeCachedir := rt.checkDirAndCreate(filepath.Join(cachedir, "forge"), "default in pfMode")
		modulesCacheDir := rt.checkDirAndCreate(filepath.Join(cachedir, "modules"), "default in pfMode")
		envsCacheDir := rt.checkDirAndCreate(filepath.Join(cachedir, "environments"), "default in pfMode")
		rt.Config = ConfigSettings{CacheDir: cachedir, ForgeCacheDir: forgeCachedir, ModulesCacheDir: modulesCacheDir, EnvCacheDir: envsCacheDir, Sources: sm, Timeout: 5, ForgeBaseURL: "https://forgeapi.puppet.com", Maxworker: rt.MaxWorker, UseCacheFallback: rt.UseCacheFallback, MaxExtractworker: rt.MaxExtractWorker, RetryGitCommands: rt.RetryGitCommands, GitObjectSyntaxNotSupported: rt.GitObjectSyntaxNotSupported}
		// default purge_levels
		rt.Config.PurgeLevels = []string{"puppetfile"}
		// puppetfile mode has no config file, so only the CLI flag can set extract_umask
		if len(rt.ExtractUmask) > 0 {
			parsedExtractUmask, err := parseExtractUmask(rt.ExtractUmask)
			if err != nil {
				return 1, err
			}
			rt.Config.ExtractUmask = parsedExtractUmask
		}
		if rt.CloneGit {
			rt.Config.CloneGitModules = true
		}
		target := rt.PFLocation
		puppetfile, err := rt.readPuppetfile(target, "", "cmdlineparam", "cmdlineparam", false)
		if err != nil {
			return 1, err
		}
		puppetfile.workDir = ""
		pfm := make(map[string]Puppetfile)
		pfm["cmdlineparam"] = puppetfile
		if err := rt.resolvePuppetfile(pfm); err != nil {
			return 1, err
		}
		return rt.finish(target)
	}
	return 1, fmt.Errorf("you need to specify at least a config file or use the Puppetfile mode")
}

// printForgeModuleDeprecationNotice prints the buffered Forge deprecation warnings unless quiet mode is set
func (rt *Runtime) printForgeModuleDeprecationNotice() {
	if rt.Quiet || len(rt.forgeModuleDeprecationNotice) == 0 {
		return
	}
	rt.Warnf(strings.TrimSuffix(rt.forgeModuleDeprecationNotice, "\n"))
}

func (rt *Runtime) finish(target string) (int, error) {
	if rt.UseMove {
		// we can not reuse the Forge cache at all when -usemove gets used, because we can not delete the -latest link for some reason
		defer rt.purgeDir(rt.Config.ForgeCacheDir, "main() -puppetfile mode with -usemove parameter")
	}

	rt.Debugf("Forge response JSON parsing took " + strconv.FormatFloat(rt.ForgeJSONParseTime, 'f', 4, 64) + " seconds")
	rt.Debugf("Forge modules metadata.json parsing took " + strconv.FormatFloat(rt.metadataJSONParseTime, 'f', 4, 64) + " seconds")

	if !rt.Check4Update {
		rt.printForgeModuleDeprecationNotice()
	}
	if !rt.Check4Update && !rt.Quiet {
		fmt.Println("Synced", target, "with", rt.SyncGitCount, "git repositories and", rt.SyncForgeCount, "Forge modules in "+strconv.FormatFloat(time.Since(rt.StartTime).Seconds(), 'f', 1, 64)+"s with git ("+strconv.FormatFloat(rt.SyncGitTime, 'f', 1, 64)+"s sync, I/O", strconv.FormatFloat(rt.IoGitTime, 'f', 1, 64)+"s) and Forge ("+strconv.FormatFloat(rt.SyncForgeTime, 'f', 1, 64)+"s query+download, I/O", strconv.FormatFloat(rt.IoForgeTime, 'f', 1, 64)+"s) using", strconv.Itoa(rt.Config.Maxworker), "resolve and", strconv.Itoa(rt.Config.MaxExtractworker), "extract workers")
		if rt.SyncTarballCount > 0 {
			fmt.Println("Processed", rt.SyncTarballCount, "tarball modules")
		}
	}
	if rt.DryRun && (rt.NeedSyncForgeCount > 0 || rt.NeedSyncGitCount > 0 || rt.NeedSyncTarballCount > 0) {
		return 1, nil
	}

	rt.checkForAndExecutePostrunCommand()
	return 0, nil
}
