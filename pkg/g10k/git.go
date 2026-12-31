package g10k

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/fatih/color"

	"golang.org/x/mod/semver"
)

// highestSemverTag returns the highest semantic-version tag from the supplied
// tag names. It mirrors ra10k's r10k:dependencies behaviour: tags that are not
// valid semantic versions are ignored, and the original (prefix- and case-
// preserving) name of the highest match is returned. It returns "" when no tag
// parses as a semantic version, so callers can tell "no comparable tag" apart
// from "highest tag is exactly the pinned one".
func highestSemverTag(tagNames []string) string {
	bestCanonical := ""
	bestOriginal := ""
	for _, tag := range tagNames {
		canonical := stripVersionPrefix(strings.ToLower(tag))
		// semver.Valid requires the leading "v"; ra10k strips it before parsing,
		// so validate against the normalized form but keep the original name.
		if canonical == "" || !semver.IsValid("v"+canonical) {
			continue
		}
		if bestCanonical == "" || semver.Compare("v"+canonical, "v"+bestCanonical) > 0 {
			bestCanonical = canonical
			bestOriginal = tag
		}
	}
	return bestOriginal
}

// stripVersionPrefix removes a single leading "v"/"V", matching the semver
// convention where an optional "v" prefixes the version (e.g. v1.2.3).
func stripVersionPrefix(tag string) string {
	if len(tag) > 0 && (tag[0] == 'v' || tag[0] == 'V') {
		return tag[1:]
	}
	return tag
}

// check4GitTagUpgrade records, under -check4update, any git module whose remote
// has a higher semantic-version tag than the one pinned. It mirrors ra10k's
// r10k:dependencies git behaviour: it reads the tags from the already-mirrored
// repository, selects the highest semantic-version tag, and reports the module
// whenever the remote is no longer in sync with the pin: it returns true (and
// prints) when a higher tag exists, and false when the remote's highest tag is
// already behind the pin. Unlike the commit-drift check this is meaningful on
// a first run, because the intent is "a newer release exists than the one
// pinned". Each module name is reported only once. The caller records the
// -check4update counter from the returned value, and only when the commit-drift
// check is not about to count the same module, so the counter fires at most
// once per module.
//
// It only ever runs for :tag pinned modules; the call site in syncToModuleDir
// gates on gitModule.tag != "". :commit and :branch pins are deliberately
// excluded: a commit is a fixed anchor that intentionally does not track
// releases, so a higher tag sitting further down the history is not something
// the pin asked to track (branch pins instead only report tip drift via the
// commit-drift check below). Tag names are compared on their normalised form
// so "v1.5.0" and "1.5.0" count as the same pin, while the operator's original
// name is what is reported.
//
// Testing note: the git-detection path cannot be self-contained unit tested.
// rt.executeCommand shells out to a real git binary via exec.CommandContext and
// is not injectable, so this function cannot be driven in isolation; the two
// pure helpers highestSemverTag() and stripVersionPrefix() each have a
// dedicated unit test (see git_test.go).
func (rt *Runtime) check4GitTagUpgrade(gitBaseName string, pinnedTag string, gitDir string) bool {
	// Guard with the runtime mutex: check4GitTagUpgrade runs from the parallel
	// source/branch/module goroutines, so the same module name (e.g. the same
	// module pinned in several sources) can be processed concurrently. Without
	// this the read/write below is a data race.
	rt.Mutex.Lock()
	if rt.latestGitUpgradeSeen[gitBaseName] {
		rt.Mutex.Unlock()
		return false
	}
	rt.latestGitUpgradeSeen[gitBaseName] = true
	rt.Mutex.Unlock()

	// gitDir is the module mirror, which already holds all remote tags, so this
	// needs no extra credentials or network round-trip.
	er := rt.executeCommand("git --git-dir "+gitDir+" tag -l", "", rt.Config.Timeout, true, false)
	if er.returnCode != 0 {
		rt.Debugf("check4GitTagUpgrade(): could not list tags for " + gitBaseName)
		return false
	}
	var tagNames []string
	for _, line := range strings.Split(er.output, "\n") {
		if tag := strings.TrimSpace(line); tag != "" {
			tagNames = append(tagNames, tag)
		}
	}
	// Only semver-pinned modules can be measured against a higher semver tag; a
	// non-semver pin (e.g. "release") is an unrelated anchor and is never
	// "outdated", so avoid comparing apples to oranges here.
	if !semver.IsValid("v" + stripVersionPrefix(strings.ToLower(pinnedTag))) {
		return false
	}
	pinnedCanonical := stripVersionPrefix(strings.ToLower(pinnedTag))
	highest := highestSemverTag(tagNames)
	if highest == "" {
		return false
	}
	// Compare on the normalised form so "v1.5.0" and "1.5.0" count as the same
	// pin, while still reporting the operator's original tag names.
	comparison := semver.Compare("v"+stripVersionPrefix(strings.ToLower(highest)), "v"+pinnedCanonical)
	if comparison == 0 {
		// The highest remote tag equals the pinned one (possibly written
		// differently, e.g. "v1.5.0" vs "1.5.0"); nothing to report.
		return false
	}

	if comparison > 0 {
		// A newer release exists than the one pinned. Print the ATTENTION line
		// and report it via the return value; the caller decides whether to
		// count it (see syncToModuleDir).
		color.Yellow("ATTENTION: git module: " + gitBaseName + " latest tag: " + highest + " currently pinned: " + pinnedTag)
		return true
	}
	// The remote's highest tag is behind the pinned one: the pin points beyond
	// what the mirror exposes (a missing or rewritten tag). Reported for
	// visibility only, so it is not treated as an available update.
	color.Yellow("ATTENTION: git module: " + gitBaseName + " remote highest tag: " + highest + " currently pinned: " + pinnedTag + " (remote is behind the pinned tag)")
	return false
}

func (rt *Runtime) resolveGitRepositories(uniqueGitModules map[string]GitModule) {
	defer rt.timeTrack(time.Now(), funcName())
	if len(uniqueGitModules) <= 0 {
		rt.Debugf("uniqueGitModules[] is empty, skipping...")
		return
	}
	// Dummy channel to coordinate the number of concurrent goroutines.
	// This channel should be buffered otherwise we will be immediately blocked
	// when trying to fill it.

	rt.Debugf("Resolving " + strconv.Itoa(len(uniqueGitModules)) + " Git modules with " + strconv.Itoa(rt.Config.Maxworker) + " workers")
	concurrentGoroutines := make(chan struct{}, rt.Config.Maxworker)
	// Fill the dummy channel with config.Maxworker empty struct.
	for i := 0; i < rt.Config.Maxworker; i++ {
		concurrentGoroutines <- struct{}{}
	}

	// The done channel indicates when a single goroutine has finished its job.
	done := make(chan bool)
	// The waitForAllJobs channel allows the main program
	// to wait until we have indeed done all the jobs.
	waitForAllJobs := make(chan bool)
	// Collect all the jobs, and since the job is finished, we can
	// release another spot for a goroutine.
	go func() {
		for _, gm := range uniqueGitModules {
			go func(gm GitModule) {
				<-done
				// Say that another goroutine can now start.
				concurrentGoroutines <- struct{}{}
			}(gm)
		}
		// We have collected all the jobs, the program can now terminate
		waitForAllJobs <- true
	}()
	wg := sync.WaitGroup{}
	wg.Add(len(uniqueGitModules))

	for url, gm := range uniqueGitModules {
		privateKey := gm.privateKey
		go func(url string, gm GitModule) {
			// Try to receive from the concurrentGoroutines channel. When we have something,
			// it means we can start a new goroutine because another one finished.
			// Otherwise, it will block the execution until an execution
			// spot is available.
			<-concurrentGoroutines
			defer wg.Done()

			if gm.useSSHAgent {
				rt.Debugf("git repo url " + url + " with loaded SSH keys from ssh-agent")
			} else if len(gm.privateKey) > 0 {
				rt.Debugf("git repo url " + url + " with SSH key " + privateKey)
			} else {
				rt.Debugf("git repo url " + url + " without ssh key")
			}

			//log.Println(config)
			// create save directory name from Git repo name
			repoDir := strings.ReplaceAll(strings.ReplaceAll(url, "/", "_"), ":", "-")
			workDir := filepath.Join(rt.Config.ModulesCacheDir, repoDir)

			success := rt.doMirrorOrUpdate(gm, workDir, "", 0)
			if !success && !rt.Config.UseCacheFallback {
				rt.Fatalf("Fatal: Failed to clone or pull " + url + " to " + workDir)
			}
			done <- true
		}(url, gm)
	}

	// Wait for all jobs to finish
	<-waitForAllJobs
	wg.Wait()
}

// doMirrorOrUpdate clones or updates the mirror in workDir. If fetchBranch is set and the mirror
// already exists, only that branch is fetched instead of updating all refs, which avoids locking
// and rewriting the whole ref index on every deploy. A failed branch fetch falls back to the full
// remote update before any purge or retry takes place.
func (rt *Runtime) doMirrorOrUpdate(gitModule GitModule, workDir string, fetchBranch string, retryCount int) bool {
	//fmt.Printf("%+v\n", gitModule)
	isControlRepo := strings.HasPrefix(workDir, rt.Config.EnvCacheDir)
	isInModulesCacheDir := strings.HasPrefix(workDir, rt.Config.ModulesCacheDir)

	explicitlyLoadSSHKey := true
	if len(gitModule.privateKey) == 0 || strings.Contains(gitModule.git, "github.com") || gitModule.useSSHAgent || strings.HasPrefix(gitModule.git, "https://") {
		if gitModule.useSSHAgent || len(gitModule.privateKey) == 0 {
			explicitlyLoadSSHKey = false
		} else if isControlRepo {
			explicitlyLoadSSHKey = true
		} else {
			explicitlyLoadSSHKey = false
		}
	}
	er := ExecResult{}
	gitCmd := "git clone --mirror " + gitModule.git + " " + workDir
	if rt.Config.CloneGitModules && !isControlRepo && !isInModulesCacheDir {
		// only clone here, because we can't be sure if a branch is used or a commit hash or tag
		// we switch to the defined reference later
		gitCmd = "git clone " + gitModule.git + " " + workDir
	}
	usedBranchFetch := false
	if isDir(workDir) {
		if rt.detectGitRemoteURLChange(workDir, gitModule.git) && isControlRepo {
			rt.purgeDir(workDir, "git remote url changed")
		} else if fetchBranch != "" {
			usedBranchFetch = true
			gitCmd = "git --git-dir " + workDir + " fetch --force origin +refs/heads/" + fetchBranch + ":refs/heads/" + fetchBranch
		} else {
			// TODO: This should be reworked to use a git library or custom code.
			// Prefer not to shell out into cli tools we can't control/audit.
			gitCmd = "git --git-dir " + workDir + " remote update --prune"
		}
	}

	// check if git URL does match NO_PROXY
	disableHttpProxy := rt.matchGitRemoteURLNoProxy(gitModule.git)

	runGitCmd := func(cmd string) ExecResult {
		if explicitlyLoadSSHKey {
			sshAddCmd := "ssh-add "
			if runtime.GOOS == "darwin" {
				sshAddCmd = "ssh-add -K "
			}
			return rt.executeCommand("ssh-agent bash -c '"+sshAddCmd+gitModule.privateKey+"; "+cmd+"'", "", rt.Config.Timeout, gitModule.ignoreUnreachable, disableHttpProxy)
		}
		return rt.executeCommand(cmd, "", rt.Config.Timeout, gitModule.ignoreUnreachable, disableHttpProxy)
	}

	er = runGitCmd(gitCmd)
	if er.returnCode != 0 && usedBranchFetch {
		// the requested branch may be missing or unreachable in this source, so update all refs as before
		rt.Debugf("fetching branch " + fetchBranch + " from " + gitModule.git + " failed, falling back to git remote update --prune")
		gitCmd = "git --git-dir " + workDir + " remote update --prune"
		er = runGitCmd(gitCmd)
	}

	if er.returnCode != 0 {
		if rt.Config.UseCacheFallback {
			rt.Warnf("WARN: git repository " + gitModule.git + " does not exist or is unreachable at this moment!")
			rt.Warnf("WARN: Trying to use cache for " + gitModule.git + " git repository")
			return false
		} else if rt.Config.RetryGitCommands && retryCount > -1 {
			rt.Warnf("WARN: git command failed: " + gitCmd + " deleting local cached repository and retrying...")
			rt.purgeDir(workDir, "doMirrorOrUpdate, because git command failed, retrying")
			return rt.doMirrorOrUpdate(gitModule, workDir, fetchBranch, retryCount-1)
		}
		rt.Warnf("WARN: git repository " + gitModule.git + " does not exist or is unreachable at this moment! Error: " + er.output)
		return false
	}

	if rt.Config.CloneGitModules && !isControlRepo && !isInModulesCacheDir {
		// if clone of git modules was specified, switch to the module and try to switch to the reference commit hash/tag/branch
		// TODO: Replace with programmitic methodology
		gitCmd = "git checkout " + gitModule.tree
		er = rt.executeCommand(gitCmd, workDir, rt.Config.Timeout, gitModule.ignoreUnreachable, disableHttpProxy)
		if er.returnCode != 0 {
			rt.Warnf("WARN: git repository " + gitModule.git + " does not exist or is unreachable at this moment! Error: " + er.output)
			return false
		}
	}

	return true
}

func (rt *Runtime) syncToModuleDir(gitModule GitModule, srcDir string, targetDir string, correspondingPuppetEnvironment string) bool {
	startedAt := time.Now()
	rt.Mutex.Lock()
	rt.SyncGitCount++
	rt.Mutex.Unlock()
	if !isDir(srcDir) {
		if rt.Config.UseCacheFallback {
			rt.Fatalf("Could not find cached git module " + srcDir)
		}
	}
	revParseCmd := "git --git-dir " + srcDir + " rev-parse --verify '" + gitModule.tree
	if !rt.Config.GitObjectSyntaxNotSupported {
		revParseCmd = revParseCmd + "^{object}'"
	} else {
		revParseCmd = revParseCmd + "'"
	}

	isControlRepo := strings.HasPrefix(srcDir, rt.Config.EnvCacheDir)

	er := rt.executeCommand(revParseCmd, "", rt.Config.Timeout, gitModule.ignoreUnreachable, false)
	hashFile := filepath.Join(targetDir, ".latest_commit")
	deployFile := filepath.Join(targetDir, ".g10k-deploy.json")
	needToSync := true
	if er.returnCode != 0 {
		if gitModule.ignoreUnreachable {
			rt.Debugf("Failed to populate module " + targetDir + " but ignore-unreachable is set. Continuing...")
			rt.purgeDir(targetDir, "syncToModuleDir, because ignore-unreachable is set for this module")
		}
		return false
	}

	// commitHash is the remote tip this module resolves to. staleOldHash is the
	// commit last deployed for it; it stays empty on a first run, in which case
	// the module is not yet "stale", just missing.
	commitHash := ""
	staleOldHash := ""
	if len(er.output) > 0 {
		commitHash = strings.TrimSuffix(er.output, "\n")
		if strings.HasPrefix(srcDir, rt.Config.EnvCacheDir) {
			if fileExists(deployFile) {
				dr := rt.readDeployResultFile(deployFile)
				// Only a *successful* deploy is a valid "currently deployed"
				// baseline; a failed deploy's signature must not be compared
				// against the remote tip.
				if dr.DeploySuccess {
					staleOldHash = dr.Signature
				}
				if dr.Signature == strings.TrimSuffix(er.output, "\n") && dr.DeploySuccess {
					needToSync = false
				}
			}
		} else {
			targetHashByte, _ := os.ReadFile(hashFile)
			targetHash := string(targetHashByte)
			staleOldHash = targetHash
			rt.Debugf("string content of " + hashFile + " is: " + targetHash)
			if targetHash == commitHash {
				needToSync = false
				rt.Debugf("Skipping, because no diff found between " + srcDir + "(" + commitHash + ") and " + targetDir + "(" + targetHash + ")")
			} else {
				rt.Debugf("Need to sync, because existing Git module: " + targetDir + " has commit " + targetHash + " and the to be synced commit is: " + commitHash)
			}
		}

	}

	// -check4update: report tag-pinned modules that have a higher
	// semantic-version tag on the remote than the pinned one (ra10k
	// r10k:dependencies style). Placed before the needToSync test on purpose:
	// a newer release can exist even when the pinned tag is already deployed
	// (needToSync == false) or on a first run, so it must not depend on it.
	// Deliberately gated on the pin being a :tag; :commit and :branch pins do
	// not track releases here and are covered only by the commit-drift check.
	tagUpgradeAvailable := false
	if rt.Check4Update && gitModule.tag != "" {
		tagUpgradeAvailable = rt.check4GitTagUpgrade(filepath.Base(targetDir), gitModule.tag, srcDir)
	}

	if needToSync && er.returnCode == 0 {
		rt.Mutex.Lock()
		// -check4update: report a genuinely stale git module whose remote tip has
		// moved past the last deployed commit, mirroring the forge ATTENTION line.
		// A first run (no prior deploy) is reported as "need to sync" instead.
		if rt.Check4Update && len(staleOldHash) > 0 {
			color.Yellow("ATTENTION: git module: " + filepath.Base(targetDir) + " latest: " + commitHash + " currently deployed: " + staleOldHash)
		}
		rt.Infof("Need to sync " + targetDir)
		rt.NeedSyncDirs = append(rt.NeedSyncDirs, targetDir)
		if _, ok := rt.NeedSyncEnvs[correspondingPuppetEnvironment]; !ok {
			rt.NeedSyncEnvs[correspondingPuppetEnvironment] = rt.empty
		}
		rt.NeedSyncGitCount++
		rt.Mutex.Unlock()

		moduleDir := "modules"
		purgeWholeEnvDir := true
		// check if it is a control repo and already exists
		if isControlRepo && isDir(targetDir) {
			// then check if it contains a Puppetfile
			gitShowCmd := "git --git-dir " + srcDir + " show " + gitModule.tree + ":Puppetfile"
			executeResult := rt.executeCommand(gitShowCmd, "", rt.Config.Timeout, true, false)
			rt.Debugf("Executing " + gitShowCmd)
			if executeResult.returnCode != 0 {
				purgeWholeEnvDir = true
			} else {
				purgeWholeEnvDir = false
				lines := strings.Split(executeResult.output, "\n")
				for _, line := range lines {
					if m := reModuledir.FindStringSubmatch(line); len(m) > 1 {
						// moduledir CLI parameter override
						if len(rt.ModuleDir) != 0 {
							moduleDir = rt.ModuleDir
						} else {
							moduleDir = normalizeDir(m[1])
						}
					}
				}
			}
		}
		// by default g10k always purges the Puppet generated types cache along with
		// the rest of the environment, like r10k would. Adding "resource_types" to
		// purge_levels opts into preserving it across control repo resyncs instead,
		// see https://puppet.com/docs/puppet/latest/environment_isolation.html
		protectResourceTypes := stringSliceContains(rt.Config.PurgeLevels, "resource_types")
		// if so delete everything except the moduledir (and optionally .resource_types)
		// where the Puppet modules reside, else simply delete the whole dir and check it out again
		if purgeWholeEnvDir {
			if protectResourceTypes {
				rt.Infof("Detected control repo change, but trying to preserve " + resourceTypesDirName + " in " + targetDir)
				rt.purgeControlRepoPreserving(targetDir, []string{filepath.Join(targetDir, resourceTypesDirName)})
			} else {
				rt.purgeDir(targetDir, "need to sync")
			}
		} else if !stringSliceContains(rt.Config.PurgeLevels, "environment") && rt.purgeDeletedControlRepoContent(srcDir, targetDir, gitModule.tree) {
			rt.Debugf("Detected control repo change, keeping unmanaged content in " + targetDir + ", because purge_levels does not contain environment")
		} else {
			preserve := []string{filepath.Join(targetDir, moduleDir)}
			if protectResourceTypes {
				preserve = append(preserve, filepath.Join(targetDir, resourceTypesDirName))
			}
			rt.Infof("Detected control repo change, but trying to preserve module dir " + filepath.Join(targetDir, moduleDir))
			rt.purgeControlRepoPreserving(targetDir, preserve)
		}

		if !rt.DryRun && !rt.Config.CloneGitModules || isControlRepo {
			if rt.PFMode {
				rt.purgeDir(targetDir, "git dir with changes in -puppetfile mode")
			}
			rt.checkDirAndCreate(targetDir, "git dir")
			gitArchiveArgs := []string{"--git-dir", srcDir, "archive", gitModule.tree}
			cmd := exec.Command("git", gitArchiveArgs...)
			rt.Debugf("Executing git --git-dir " + srcDir + " archive " + gitModule.tree)
			cmdOut, err := cmd.StdoutPipe()
			if err != nil {
				if gitModule.ignoreUnreachable {
					rt.Infof("Failed to populate module " + targetDir + " but ignore-unreachable is set. Continuing...")
					return false
				}
				rt.Fatalf("syncToModuleDir(): Failed to execute command: git --git-dir " + srcDir + " archive " + gitModule.tree + " Error: " + err.Error())
			}
			_ = cmd.Start() // FIXME: error should be handled

			before := time.Now()
			rt.unTar(cmdOut, targetDir)
			duration := time.Since(before).Seconds()
			rt.Mutex.Lock()
			rt.IoGitTime += duration
			rt.Mutex.Unlock()

			err = cmd.Wait()
			if err != nil {
				rt.Fatalf("syncToModuleDir(): Failed to execute command: git --git-dir " + srcDir + " archive " + gitModule.tree + " Error: " + err.Error())
				//"\nIf you are using GitLab please ensure that you've added your deploy key to your repository." +
				//"\nThe Puppet environment which is using this unresolveable repository is " + correspondingPuppetEnvironment)
			}

			rt.Verbosef("syncToModuleDir(): Executing git --git-dir " + srcDir + " archive " + gitModule.tree + " took " + strconv.FormatFloat(duration, 'f', 5, 64) + "s")

			commitHash := strings.TrimSuffix(er.output, "\n")
			if isControlRepo {
				rt.Debugf("Writing to deploy file " + deployFile)
				dr := DeployResult{
					Name:      gitModule.tree,
					Signature: commitHash,
					StartedAt: startedAt,
				}
				rt.writeStructJSONFile(deployFile, dr)
			} else {
				rt.Debugf("Writing hash " + commitHash + " from command " + revParseCmd + " to " + hashFile)
				f, _ := os.Create(hashFile)
				defer func() { _ = f.Close() }()
				_, _ = f.WriteString(commitHash) // FIXME: error should be handled
				_ = f.Sync()                     // FIXME: error should be handled
			}

		} else if rt.Config.CloneGitModules {
			return rt.doMirrorOrUpdate(gitModule, targetDir, "", 0)
		}
	} else if tagUpgradeAvailable {
		// A newer release tag exists but the tip has not drifted from the
		// deployed commit, so the commit-drift check above did not count this
		// module. Count it here so the -check4update counter fires at most once
		// per module, even when a tag upgrade coincides with commit drift.
		rt.Mutex.Lock()
		rt.NeedSyncGitCount++
		rt.Mutex.Unlock()
	}
	return true
}

func (rt *Runtime) detectDefaultBranch(gitDir string) string {
	remoteShowOriginCmd := "git ls-remote --symref " + gitDir
	er := rt.executeCommand(remoteShowOriginCmd, "", rt.Config.Timeout, false, false)
	foundRefs := strings.Split(er.output, "\n")
	if len(foundRefs) < 1 {
		rt.Fatalf("Unable to detect default branch for git repository with command git ls-remote --symref " + gitDir)
	}
	// should look like this:
	// ref: refs/heads/main\tHEAD
	headBranchParts := strings.Split(foundRefs[0], "\t")
	defaultBranch := strings.TrimPrefix(string(headBranchParts[0]), "ref: refs/heads/")
	//fmt.Println(defaultBranch)
	return defaultBranch
}

func (rt *Runtime) detectGitRemoteURLChange(d string, url string) bool {
	gitRemoteCmd := "git --git-dir " + d + " remote -v"

	er := rt.executeCommand(gitRemoteCmd, "", rt.Config.Timeout, false, false)
	if er.returnCode != 0 {
		rt.Warnf("WARN: Could not detect remote URL for git repository " + d + " trying to purge it and mirror it again")
		return true
	}

	f := strings.Fields(er.output)
	if len(f) < 3 {
		rt.Warnf("WARN: Could not detect remote URL for git repository " + d + " trying to purge it and mirror it again")
		return true
	}
	configuredRemote := f[1]
	return configuredRemote != url
}

func (rt *Runtime) purgeDeletedControlRepoContent(gitDir string, envDir string, tree string) bool {
	deployFile := filepath.Join(envDir, ".g10k-deploy.json")
	if !fileExists(deployFile) {
		return false
	}
	dr := rt.readDeployResultFile(deployFile)
	if len(dr.Signature) == 0 {
		return false
	}
	er := rt.executeCommand("git --git-dir "+gitDir+" diff --name-only --no-renames --diff-filter=DT -z "+dr.Signature+" "+tree, "", rt.Config.Timeout, true, false)
	if er.returnCode != 0 {
		rt.Debugf("Could not detect deleted control repo content between " + dr.Signature + " and " + tree + ": " + er.output)
		return false
	}
	for _, file := range strings.Split(er.output, "\x00") {
		if len(file) == 0 {
			continue
		}
		path := filepath.Join(envDir, filepath.FromSlash(file))
		rt.purgeDir(path, "purgeDeletedControlRepoContent")
		// remove directories that became empty, like git does
		for dir := filepath.Dir(path); dir != envDir && strings.HasPrefix(dir, envDir); dir = filepath.Dir(dir) {
			if os.Remove(dir) != nil {
				break
			}
		}
	}
	return true
}
