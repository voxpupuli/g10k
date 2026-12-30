package g10k

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"
)

// resourceTypesDirName is the name of the directory Puppet writes generated
// resource type metadata into, relative to an environment's root.
// See https://puppet.com/docs/puppet/latest/environment_isolation.html
const resourceTypesDirName = ".resource_types"

// generateTypesForEnvironment runs `puppet generate types` for the given
// environment, emulating r10k's deploy.generate_types setting:
// https://github.com/puppetlabs/r10k/blob/main/doc/dynamic-environments/configuration.mkd#generate_types
//
// basedir is the source's basedir (the parent of all its environment
// directories) and dirname is the environment's directory name inside it,
// matching the --environmentpath/--environment arguments r10k passes to
// puppet. The command is run without a shell so paths containing spaces or
// other special characters are passed through unchanged.
func (rt *Runtime) generateTypesForEnvironment(basedir string, dirname string) {
	if !rt.Config.GenerateTypes {
		return
	}
	if rt.DryRun || rt.PFMode {
		return
	}

	if _, err := exec.LookPath(rt.Config.PuppetPath); err != nil {
		rt.Warnf(fmt.Sprintf("WARNING: generate_types is enabled, but puppet_path '%s' is not executable, skipping type generation for environment %s. Error: %s", rt.Config.PuppetPath, dirname, err.Error()))
		return
	}

	ctx := context.Background()
	if rt.Config.GenerateTypesTimeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, time.Duration(rt.Config.GenerateTypesTimeout)*time.Second)
		defer cancel()
	}
	args := []string{"generate", "types", "--environment", dirname, "--environmentpath", basedir, "--config", rt.Config.PuppetConf}
	rt.Debugf(fmt.Sprintf("Generating puppet types for environment '%s': %s %v", dirname, rt.Config.PuppetPath, args))
	cmd := exec.CommandContext(ctx, rt.Config.PuppetPath, args...)
	cmd.WaitDelay = time.Second
	out, err := cmd.CombinedOutput()
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		rt.Warnf(fmt.Sprintf("WARNING: puppet generate types for environment %s timed out after %ds: %s", dirname, rt.Config.GenerateTypesTimeout, string(out)))
		rt.Mutex.Lock()
		rt.generateTypesTimedOut = append(rt.generateTypesTimedOut, dirname)
		rt.Mutex.Unlock()
	} else if err != nil {
		rt.Warnf(fmt.Sprintf("WARNING: failed to generate puppet types for environment %s: %s: %s", dirname, err.Error(), string(out)))
	}
}
