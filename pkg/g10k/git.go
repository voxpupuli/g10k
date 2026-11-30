package g10k

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/voxpupuli/g10k/pkg/g10k/gitmodule"
)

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

			success := rt.doMirrorOrUpdate(gm, workDir, 0)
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

// gitOperation runs fn with the configured timeout and logs its duration.
func (rt *Runtime) gitOperation(desc string, allowFail bool, fn func(ctx context.Context) error) error {
	rt.Debugf(desc)
	ctx := context.Background()
	if rt.Config.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(rt.Config.Timeout)*time.Second)
		defer cancel()
	}
	before := time.Now()
	err := fn(ctx)
	took := desc + " took " + strconv.FormatFloat(time.Since(before).Seconds(), 'f', 5, 64) + "s"
	if err != nil && (allowFail || rt.Config.UseCacheFallback) {
		rt.Debugf(took)
	} else {
		rt.Verbosef(took)
	}
	return err
}

// remoteOptions returns how to authenticate against the remote of gitModule.
// The configured SSH key is used for control repositories and for modules,
// unless the module uses the SSH agent or is hosted on github.com or served
// via https.
func (rt *Runtime) remoteOptions(gitModule GitModule, isControlRepo bool) gitmodule.RemoteOptions {
	if len(gitModule.privateKey) == 0 || gitModule.useSSHAgent {
		return gitmodule.RemoteOptions{}
	}
	if !isControlRepo && (strings.Contains(gitModule.git, "github.com") || strings.HasPrefix(gitModule.git, "https://")) {
		return gitmodule.RemoteOptions{}
	}
	return gitmodule.RemoteOptions{PrivateKeyFile: gitModule.privateKey}
}

// withRepository opens the repository in dir, runs fn and closes it again.
func withRepository(dir string, fn func(repo *gitmodule.Repository) error) error {
	repo, err := gitmodule.Open(dir)
	if err != nil {
		return err
	}
	defer func() { _ = repo.Close() }()
	return fn(repo)
}

func (rt *Runtime) doMirrorOrUpdate(gitModule GitModule, workDir string, retryCount int) bool {
	isControlRepo := strings.HasPrefix(workDir, rt.Config.EnvCacheDir)
	isInModulesCacheDir := strings.HasPrefix(workDir, rt.Config.ModulesCacheDir)
	// only clone here, because we can't be sure if a branch is used or a commit hash or tag
	// we switch to the defined reference later
	cloneWithWorktree := rt.Config.CloneGitModules && !isControlRepo && !isInModulesCacheDir
	opts := rt.remoteOptions(gitModule, isControlRepo)

	if isDir(workDir) && rt.detectGitRemoteURLChange(workDir, gitModule.git) && isControlRepo {
		rt.purgeDir(workDir, "git remote url changed")
	}

	desc := "Mirroring " + gitModule.git + " to " + workDir
	operation := func(ctx context.Context) error {
		repo, err := gitmodule.Mirror(ctx, gitModule.git, workDir, opts)
		if err != nil {
			return err
		}
		return repo.Close()
	}
	if isDir(workDir) {
		desc = "Updating " + workDir + " from " + gitModule.git
		operation = func(ctx context.Context) error {
			return withRepository(workDir, func(repo *gitmodule.Repository) error {
				return repo.Update(ctx, opts)
			})
		}
	} else if cloneWithWorktree {
		desc = "Cloning " + gitModule.git + " to " + workDir
		operation = func(ctx context.Context) error {
			repo, err := gitmodule.Clone(ctx, gitModule.git, workDir, opts)
			if err != nil {
				return err
			}
			return repo.Close()
		}
	}
	if len(opts.PrivateKeyFile) > 0 {
		desc += " with SSH key " + opts.PrivateKeyFile
	}
	if noProxy, ok := gitmodule.MatchNoProxy(gitModule.git); ok {
		rt.Debugf("found NO_PROXY setting " + noProxy + " matching " + gitModule.git + ", connecting without proxy")
	}

	if err := rt.gitOperation(desc, gitModule.ignoreUnreachable, operation); err != nil {
		if rt.Config.UseCacheFallback {
			rt.Warnf("WARN: git repository " + gitModule.git + " does not exist or is unreachable at this moment!")
			rt.Warnf("WARN: Trying to use cache for " + gitModule.git + " git repository")
			return false
		} else if rt.Config.RetryGitCommands && retryCount > -1 {
			rt.Warnf("WARN: " + desc + " failed, deleting local cached repository and retrying... Error: " + err.Error())
			rt.purgeDir(workDir, "doMirrorOrUpdate, because git operation failed, retrying")
			return rt.doMirrorOrUpdate(gitModule, workDir, retryCount-1)
		}
		rt.Warnf("WARN: git repository " + gitModule.git + " does not exist or is unreachable at this moment! Error: " + err.Error())
		return false
	}

	if cloneWithWorktree {
		// switch to the referenced commit hash/tag/branch
		err := rt.gitOperation("Checking out "+gitModule.tree+" in "+workDir, gitModule.ignoreUnreachable, func(context.Context) error {
			return withRepository(workDir, func(repo *gitmodule.Repository) error {
				return repo.Checkout(gitModule.tree)
			})
		})
		if err != nil {
			rt.Warnf("WARN: git repository " + gitModule.git + " does not exist or is unreachable at this moment! Error: " + err.Error())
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
	isControlRepo := strings.HasPrefix(srcDir, rt.Config.EnvCacheDir)

	repo, err := gitmodule.Open(srcDir)
	var revision *gitmodule.Revision
	if err == nil {
		defer func() { _ = repo.Close() }()
		err = rt.gitOperation("Resolving "+gitModule.tree+" in "+srcDir, gitModule.ignoreUnreachable, func(context.Context) error {
			var err error
			revision, err = repo.Resolve(gitModule.tree)
			return err
		})
	}
	if err != nil {
		rt.Debugf("Failed to resolve " + gitModule.tree + " in " + srcDir + ": " + err.Error())
		if gitModule.ignoreUnreachable {
			rt.Debugf("Failed to populate module " + targetDir + " but ignore-unreachable is set. Continuing...")
			rt.purgeDir(targetDir, "syncToModuleDir, because ignore-unreachable is set for this module")
		}
		return false
	}

	commitHash := revision.ID()
	hashFile := filepath.Join(targetDir, ".latest_commit")
	deployFile := filepath.Join(targetDir, ".g10k-deploy.json")
	needToSync := true
	if isControlRepo {
		if fileExists(deployFile) {
			dr := rt.readDeployResultFile(deployFile)
			if dr.Signature == commitHash && dr.DeploySuccess {
				needToSync = false
			}
		}
	} else {
		targetHashByte, _ := os.ReadFile(hashFile)
		targetHash := string(targetHashByte)
		rt.Debugf("string content of " + hashFile + " is: " + targetHash)
		if targetHash == commitHash {
			needToSync = false
			rt.Debugf("Skipping, because no diff found between " + srcDir + "(" + commitHash + ") and " + targetDir + "(" + targetHash + ")")
		} else {
			rt.Debugf("Need to sync, because existing Git module: " + targetDir + " has commit " + targetHash + " and the to be synced commit is: " + commitHash)
		}
	}
	if !needToSync {
		return true
	}

	rt.Mutex.Lock()
	rt.Infof("Need to sync " + targetDir)
	rt.NeedSyncDirs = append(rt.NeedSyncDirs, targetDir)
	if _, ok := rt.NeedSyncEnvs[correspondingPuppetEnvironment]; !ok {
		rt.NeedSyncEnvs[correspondingPuppetEnvironment] = rt.empty
	}
	rt.NeedSyncGitCount++
	rt.Mutex.Unlock()

	// if an existing control repo contains a Puppetfile, delete everything
	// except the moduledir where the Puppet modules reside, else simply
	// delete the whole dir and export it again
	if moduleDir, ok := rt.preservableModuleDir(revision, targetDir, isControlRepo); ok {
		rt.Infof("Detected control repo change, but trying to preserve module dir " + filepath.Join(targetDir, moduleDir))
		rt.purgeControlRepoExceptModuledir(targetDir, moduleDir)
	} else {
		rt.purgeDir(targetDir, "need to sync")
	}

	if rt.Config.CloneGitModules && !isControlRepo {
		return rt.doMirrorOrUpdate(gitModule, targetDir, 0)
	}
	if rt.DryRun && !isControlRepo {
		return true
	}

	if rt.PFMode {
		rt.purgeDir(targetDir, "git dir with changes in -puppetfile mode")
	}
	rt.checkDirAndCreate(targetDir, "git dir")
	before := time.Now()
	err = rt.gitOperation("Exporting "+gitModule.tree+" of "+srcDir+" to "+targetDir, gitModule.ignoreUnreachable, func(context.Context) error {
		return revision.Export(targetDir, gitmodule.ExportOptions{Skip: rt.matchSkiplistContent})
	})
	rt.Mutex.Lock()
	rt.IoGitTime += time.Since(before).Seconds()
	rt.Mutex.Unlock()
	if err != nil {
		if gitModule.ignoreUnreachable {
			rt.Infof("Failed to populate module " + targetDir + " but ignore-unreachable is set. Continuing...")
			return false
		}
		rt.Fatalf("syncToModuleDir(): Failed to export " + gitModule.tree + " of " + srcDir + " to " + targetDir + " Error: " + err.Error())
		return false
	}

	if isControlRepo {
		rt.Debugf("Writing to deploy file " + deployFile)
		rt.writeStructJSONFile(deployFile, DeployResult{
			Name:      gitModule.tree,
			Signature: commitHash,
			StartedAt: startedAt,
		})
	} else {
		rt.Debugf("Writing hash " + commitHash + " of " + gitModule.tree + " to " + hashFile)
		if err := os.WriteFile(hashFile, []byte(commitHash), 0o644); err != nil {
			rt.Fatalf("syncToModuleDir(): Failed to write " + hashFile + " Error: " + err.Error())
			return false
		}
	}
	return true
}

// preservableModuleDir returns the moduledir of the Puppetfile in revision
// if targetDir is an existing control repository environment, whose module
// directory can be kept while the rest of the environment is replaced.
func (rt *Runtime) preservableModuleDir(revision *gitmodule.Revision, targetDir string, isControlRepo bool) (string, bool) {
	if !isControlRepo || !isDir(targetDir) {
		return "", false
	}
	rt.Debugf("Reading Puppetfile of " + revision.Name())
	content, err := revision.ReadFile("Puppetfile")
	if err != nil {
		if !errors.Is(err, gitmodule.ErrNotFound) {
			rt.Debugf("Failed to read Puppetfile: " + err.Error())
		}
		return "", false
	}
	moduleDir := "modules"
	for _, line := range strings.Split(string(content), "\n") {
		if m := reModuledir.FindStringSubmatch(line); len(m) > 1 {
			// moduledir CLI parameter override
			if len(rt.ModuleDir) != 0 {
				moduleDir = rt.ModuleDir
			} else {
				moduleDir = normalizeDir(m[1])
			}
		}
	}
	return moduleDir, true
}

// detectDefaultBranch returns the branch HEAD of the repository in gitDir
// points to, or an empty string if it can not be determined.
func (rt *Runtime) detectDefaultBranch(gitDir string) string {
	var branch string
	err := withRepository(gitDir, func(repo *gitmodule.Repository) error {
		var err error
		branch, err = repo.DefaultBranch()
		return err
	})
	if err != nil {
		rt.Debugf("Unable to detect default branch of git repository " + gitDir + ": " + err.Error())
	}
	return branch
}

// detectGitRemoteURLChange reports whether the repository in dir does not
// use url as its remote (anymore) or its remote can not be determined.
func (rt *Runtime) detectGitRemoteURLChange(dir string, url string) bool {
	var configuredRemote string
	err := withRepository(dir, func(repo *gitmodule.Repository) error {
		var err error
		configuredRemote, err = repo.RemoteURL()
		return err
	})
	if err != nil {
		rt.Warnf("WARN: Could not detect remote URL for git repository " + dir + " trying to purge it and mirror it again")
		return true
	}
	return configuredRemote != url
}

// gitRefNames returns the branch names of the repository in gitDir,
// followed by its tag names if tags is set.
func (rt *Runtime) gitRefNames(gitDir string, tags bool) []string {
	var names []string
	err := withRepository(gitDir, func(repo *gitmodule.Repository) error {
		branches, err := repo.Branches()
		if err != nil {
			return err
		}
		names = branches
		if tags {
			tagNames, err := repo.Tags()
			if err != nil {
				return err
			}
			names = append(names, tagNames...)
		}
		return nil
	})
	if err != nil {
		rt.Fatalf("Failed to list branches of git repository " + gitDir + " Error: " + err.Error())
		return nil
	}
	return names
}
