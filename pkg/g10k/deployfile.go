package g10k

import (
	"path/filepath"
	"time"
)

// initDeployResultFile writes the initial .g10k-deploy.json of a deployment
// which is not yet finished and therefore not yet successful.
// It is called when a Puppet environment (or the Puppetfile of -puppetfile mode)
// is about to be deployed, see DeployResult.
func (rt *Runtime) initDeployResultFile(deployFile string, name string, signature string, startedAt time.Time) {
	rt.Debugf("Writing to deploy file " + deployFile)
	dr := DeployResult{
		Name:      name,
		Signature: signature,
		StartedAt: startedAt,
	}
	rt.writeStructJSONFile(deployFile, dr)
}

// finishDeployResultFile marks an existing .g10k-deploy.json as successfully
// deployed and records when the deployment finished, where the control
// repository lives and the checksum of the used Puppetfile.
// It does nothing unless the deploy file already exists, so a deployment which
// never wrote its deploy file (or failed before finishing) is left untouched.
// An empty puppetfilePath skips the Puppetfile checksum, e.g. for Puppet
// environments without a Puppetfile.
// The pf of the deployed environment is used to add per-module deploy details
// when they are enabled, see reportModules(). Environments without a Puppetfile
// pass a Puppetfile without module maps, so no modules are added.
func (rt *Runtime) finishDeployResultFile(deployFile string, gitDir string, gitURL string, puppetfilePath string, pf Puppetfile) {
	if !fileExists(deployFile) {
		return
	}
	rt.Debugf("Finishing writing to deploy file " + deployFile)
	dr := rt.readDeployResultFile(deployFile)
	dr.DeploySuccess = true
	dr.FinishedAt = time.Now()
	if puppetfilePath != "" {
		dr.PuppetfileChecksum = rt.getSha256sumFile(puppetfilePath)
	}
	dr.GitDir = gitDir
	dr.GitURL = gitURL
	if modules := rt.collectDeployModules(pf); len(modules) > 0 {
		dr.Modules = modules
	}
	rt.writeStructJSONFile(deployFile, dr)
}

// initPuppetfileModeDeployResult writes the initial .g10k-deploy.json in the
// working directory of a -puppetfile run, so that the deployment of the
// current working directory is reported the same way Puppet environments
// deployed with -config are. The signature of a -puppetfile deployment is
// the checksum of the used Puppetfile, as no control repository commit
// exists.
// The file is later finished by resolvePuppetfile(), or left with
// deploy_success false when the deployment fails.
// Nothing is written in dryrun mode, which -check4update implies.
func (rt *Runtime) initPuppetfileModeDeployResult(pf Puppetfile) {
	if rt.DryRun {
		return
	}
	deployFile := filepath.Join(pf.workDir, ".g10k-deploy.json")
	rt.initDeployResultFile(deployFile, rt.PFLocation, rt.getSha256sumFile(pf.puppetfilePath), time.Now())
}
