package gitmodule

import (
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/storer"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/plumbing/transport/client"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
	"github.com/go-git/go-git/v5/plumbing/transport/server"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
	"golang.org/x/net/http/httpproxy"
)

// RemoteOptions configures how a remote repository is contacted.
type RemoteOptions struct {
	// PrivateKeyFile is an SSH private key used for SSH remotes (the
	// equivalent of `ssh-agent bash -c 'ssh-add KEY; git ...'`).
	// When empty, keys from the running SSH agent and the default identity
	// files in ~/.ssh are offered, like OpenSSH does.
	PrivateKeyFile string
}

// defaultIdentityFiles mirrors the identities OpenSSH tries by default.
var defaultIdentityFiles = []string{"id_ed25519", "id_ecdsa", "id_rsa"}

var installTransportsOnce sync.Once

// installTransports replaces the go-git transports that would otherwise
// deviate from the git CLI behaviour g10k relied on:
//   - file:// and local paths are served in-process instead of spawning
//     git-upload-pack, so no git binary is required.
//   - http(s) honours g10k's NO_PROXY substring semantics without mutating
//     the process environment.
func installTransports() {
	installTransportsOnce.Do(func() {
		client.InstallProtocol("file", server.NewServer(localLoader{}))

		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.Proxy = ProxyFromEnvironment
		httpClient := githttp.NewClient(&http.Client{Transport: tr})
		client.InstallProtocol("http", httpClient)
		client.InstallProtocol("https", httpClient)
	})
}

// localLoader loads bare repositories as well as worktree repositories
// (with a .git directory) for the in-process file transport.
type localLoader struct{}

func (localLoader) Load(ep *transport.Endpoint) (storer.Storer, error) {
	dir := ep.Path
	if fi, err := os.Stat(filepath.Join(dir, ".git")); err == nil && fi.IsDir() {
		dir = filepath.Join(dir, ".git")
	} else if _, err := os.Stat(filepath.Join(dir, "config")); err != nil {
		return nil, transport.ErrRepositoryNotFound
	}
	return filesystem.NewStorage(osfs.New(dir), cache.NewObjectLRUDefault()), nil
}

// MatchNoProxy reports whether rawURL contains one of the comma separated
// entries of the NO_PROXY or no_proxy environment variables as a substring
// and returns the matching entry.
func MatchNoProxy(rawURL string) (string, bool) {
	for _, env := range []string{"NO_PROXY", "no_proxy"} {
		for _, np := range strings.Split(os.Getenv(env), ",") {
			if np = strings.TrimSpace(np); np != "" && strings.Contains(rawURL, np) {
				return np, true
			}
		}
	}
	return "", false
}

// ProxyFromEnvironment returns the proxy to use for req. Requests matching
// MatchNoProxy bypass any proxy; everything else follows the standard
// HTTP_PROXY/HTTPS_PROXY/NO_PROXY handling. The environment is evaluated on
// every call.
func ProxyFromEnvironment(req *http.Request) (*url.URL, error) {
	if _, ok := MatchNoProxy(req.URL.String()); ok {
		return nil, nil
	}
	return httpproxy.FromEnvironment().ProxyFunc()(req.URL)
}

// authMethod returns the authentication for remoteURL and a function that
// releases resources (e.g. the SSH agent connection) once the remote
// operation finished. A nil AuthMethod lets go-git use its defaults, which
// include credentials embedded in http(s) URLs.
func authMethod(remoteURL string, opts RemoteOptions) (transport.AuthMethod, func(), error) {
	noop := func() {}
	ep, err := transport.NewEndpoint(remoteURL)
	if err != nil {
		return nil, noop, fmt.Errorf("invalid remote URL %q: %w", remoteURL, err)
	}
	if ep.Protocol != "ssh" {
		return nil, noop, nil
	}
	user := ep.User
	if user == "" {
		user = "git"
	}
	if opts.PrivateKeyFile != "" {
		auth, err := gitssh.NewPublicKeysFromFile(user, opts.PrivateKeyFile, "")
		if err != nil {
			return nil, noop, fmt.Errorf("loading SSH private key %s: %w", opts.PrivateKeyFile, err)
		}
		return auth, noop, nil
	}

	signers, closer := defaultSigners()
	auth := &gitssh.PublicKeysCallback{
		User: user,
		Callback: func() ([]ssh.Signer, error) {
			if len(signers) == 0 {
				return nil, errors.New("no SSH identities available: SSH agent not reachable via SSH_AUTH_SOCK and no unencrypted default identity found in ~/.ssh")
			}
			return signers, nil
		},
	}
	return auth, closer, nil
}

// defaultSigners collects the keys of the SSH agent (if any) followed by the
// unencrypted default identity files, similar to OpenSSH's default order.
func defaultSigners() ([]ssh.Signer, func()) {
	var signers []ssh.Signer
	closer := func() {}
	if sock := os.Getenv("SSH_AUTH_SOCK"); sock != "" {
		if conn, err := net.Dial("unix", sock); err == nil {
			closer = func() { _ = conn.Close() }
			if s, err := agent.NewClient(conn).Signers(); err == nil {
				signers = append(signers, s...)
			}
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		for _, name := range defaultIdentityFiles {
			pem, err := os.ReadFile(filepath.Join(home, ".ssh", name))
			if err != nil {
				continue
			}
			if s, err := ssh.ParsePrivateKey(pem); err == nil {
				signers = append(signers, s)
			}
		}
	}
	return signers, closer
}
