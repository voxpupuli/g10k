package gitmodule

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/pem"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/go-git/go-git/v5/plumbing/transport"
	gitssh "github.com/go-git/go-git/v5/plumbing/transport/ssh"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/crypto/ssh"
	"golang.org/x/crypto/ssh/agent"
)

func clearProxyEnv(t *testing.T) {
	t.Helper()
	for _, k := range []string{"NO_PROXY", "no_proxy", "HTTP_PROXY", "http_proxy", "HTTPS_PROXY", "https_proxy", "REQUEST_METHOD"} {
		t.Setenv(k, "")
	}
}

func TestMatchNoProxy(t *testing.T) {
	tests := []struct {
		name, noProxy, noProxyLower, url, match string
	}{
		{name: "scheme and host", noProxy: "https://localgit.domain.tld", url: "https://localgit.domain.tld/foo/bar.git", match: "https://localgit.domain.tld"},
		{name: "domain substring", noProxy: "other.tld, domain.tld", url: "https://git.domain.tld/x.git", match: "domain.tld"},
		{name: "lower case variable", noProxyLower: "git.internal", url: "http://git.internal/x.git", match: "git.internal"},
		{name: "empty entries ignored", noProxy: ",,", url: "https://github.com/x.git"},
		{name: "no match", noProxy: "example.com", url: "https://github.com/x.git"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			clearProxyEnv(t)
			t.Setenv("NO_PROXY", tt.noProxy)
			t.Setenv("no_proxy", tt.noProxyLower)
			match, ok := MatchNoProxy(tt.url)
			assert.Equal(t, tt.match != "", ok)
			assert.Equal(t, tt.match, match)
		})
	}
}

func TestProxyFromEnvironment(t *testing.T) {
	clearProxyEnv(t)
	t.Setenv("HTTPS_PROXY", "http://proxy.example.com:3128")
	t.Setenv("NO_PROXY", "https://localgit.domain.tld")

	req, err := http.NewRequest(http.MethodGet, "https://localgit.domain.tld/foo/bar.git/info/refs", nil)
	require.NoError(t, err)
	proxy, err := ProxyFromEnvironment(req)
	require.NoError(t, err)
	assert.Nil(t, proxy, "g10k NO_PROXY substring match bypasses the proxy")

	req, err = http.NewRequest(http.MethodGet, "https://github.com/foo/bar.git/info/refs", nil)
	require.NoError(t, err)
	proxy, err = ProxyFromEnvironment(req)
	require.NoError(t, err)
	require.NotNil(t, proxy)
	assert.Equal(t, "proxy.example.com:3128", proxy.Host)

	// the environment is read on every call
	t.Setenv("HTTPS_PROXY", "")
	proxy, err = ProxyFromEnvironment(req)
	require.NoError(t, err)
	assert.Nil(t, proxy)
}

func writePrivateKey(t *testing.T, path string) ssh.PublicKey {
	t.Helper()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err)
	block, err := ssh.MarshalPrivateKey(priv, "")
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o700))
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(block), 0o600))
	sshPub, err := ssh.NewPublicKey(pub)
	require.NoError(t, err)
	return sshPub
}

// isolateSSH removes the SSH agent and default identities from the test.
func isolateSSH(t *testing.T) string {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("SSH_AUTH_SOCK", "")
	return home
}

func callbackSigners(t *testing.T, auth transport.AuthMethod) ([]ssh.Signer, error) {
	t.Helper()
	cb, ok := auth.(*gitssh.PublicKeysCallback)
	require.True(t, ok, "expected *ssh.PublicKeysCallback, got %T", auth)
	return cb.Callback()
}

func TestAuthMethodNonSSH(t *testing.T) {
	for _, url := range []string{"https://github.com/x/y.git", "http://user:pass@host/y.git", "/tmp/local.git", "file:///tmp/local.git"} {
		auth, release, err := authMethod(url, RemoteOptions{PrivateKeyFile: "/does/not/matter"})
		require.NoError(t, err, url)
		release()
		assert.Nil(t, auth, url)
	}
}

func TestAuthMethodExplicitKey(t *testing.T) {
	isolateSSH(t)
	keyFile := filepath.Join(t.TempDir(), "deploy_key")
	pub := writePrivateKey(t, keyFile)

	tests := map[string]string{
		"git@local.git.server:foo/bar.git":     "git",
		"ssh://deploy@git.example.com/bar.git": "deploy",
		"ssh://git.example.com:2222/bar.git":   "git",
		"deploy@git.example.com:/srv/repo.git": "deploy",
	}
	for url, user := range tests {
		t.Run(url, func(t *testing.T) {
			auth, release, err := authMethod(url, RemoteOptions{PrivateKeyFile: keyFile})
			require.NoError(t, err)
			defer release()
			keys, ok := auth.(*gitssh.PublicKeys)
			require.True(t, ok, "got %T", auth)
			assert.Equal(t, user, keys.User)
			assert.Equal(t, pub.Marshal(), keys.Signer.PublicKey().Marshal())
		})
	}

	_, _, err := authMethod("git@host:x.git", RemoteOptions{PrivateKeyFile: filepath.Join(t.TempDir(), "missing")})
	assert.ErrorContains(t, err, "loading SSH private key")
}

func TestAuthMethodDefaultIdentities(t *testing.T) {
	t.Run("no identities", func(t *testing.T) {
		isolateSSH(t)
		auth, release, err := authMethod("git@host:x.git", RemoteOptions{})
		require.NoError(t, err)
		defer release()
		_, err = callbackSigners(t, auth)
		assert.ErrorContains(t, err, "no SSH identities available")
	})

	t.Run("default identity file", func(t *testing.T) {
		home := isolateSSH(t)
		pub := writePrivateKey(t, filepath.Join(home, ".ssh", "id_ed25519"))
		require.NoError(t, os.WriteFile(filepath.Join(home, ".ssh", "id_rsa"), []byte("garbage"), 0o600))

		auth, release, err := authMethod("ssh://git@host/x.git", RemoteOptions{})
		require.NoError(t, err)
		defer release()
		signers, err := callbackSigners(t, auth)
		require.NoError(t, err)
		require.Len(t, signers, 1)
		assert.Equal(t, pub.Marshal(), signers[0].PublicKey().Marshal())
	})

	t.Run("ssh agent keys come first", func(t *testing.T) {
		home := isolateSSH(t)
		filePub := writePrivateKey(t, filepath.Join(home, ".ssh", "id_ecdsa"))

		_, agentPriv, err := ed25519.GenerateKey(rand.Reader)
		require.NoError(t, err)
		keyring := agent.NewKeyring()
		require.NoError(t, keyring.Add(agent.AddedKey{PrivateKey: agentPriv}))
		sock := filepath.Join(t.TempDir(), "agent.sock")
		listener, err := net.Listen("unix", sock)
		require.NoError(t, err)
		t.Cleanup(func() { _ = listener.Close() })
		go func() {
			for {
				conn, err := listener.Accept()
				if err != nil {
					return
				}
				go func() { _ = agent.ServeAgent(keyring, conn) }()
			}
		}()
		t.Setenv("SSH_AUTH_SOCK", sock)

		auth, release, err := authMethod("git@host:x.git", RemoteOptions{})
		require.NoError(t, err)
		defer release()
		signers, err := callbackSigners(t, auth)
		require.NoError(t, err)
		require.Len(t, signers, 2)
		agentPub, err := ssh.NewPublicKey(agentPriv.Public())
		require.NoError(t, err)
		assert.Equal(t, agentPub.Marshal(), signers[0].PublicKey().Marshal())
		assert.Equal(t, filePub.Marshal(), signers[1].PublicKey().Marshal())
	})
}

func TestLocalLoader(t *testing.T) {
	s := newStandardFixture(t)
	mirror := mirrorOf(t, s.dir)

	for _, dir := range []string{s.dir, mirror.Path()} {
		st, err := localLoader{}.Load(&transport.Endpoint{Protocol: "file", Path: dir})
		require.NoError(t, err, dir)
		_, err = st.Reference("refs/heads/main")
		assert.NoError(t, err, dir)
	}

	_, err := localLoader{}.Load(&transport.Endpoint{Protocol: "file", Path: t.TempDir()})
	assert.ErrorIs(t, err, transport.ErrRepositoryNotFound)
}

func TestMirrorIsValidForGitCLI(t *testing.T) {
	s := newStandardFixture(t)
	r := mirrorOf(t, s.dir)

	s.deleteRef("refs/tags/v2.0")
	s.setRef("refs/heads/dev", s.first)
	require.NoError(t, r.Update(t.Context(), RemoteOptions{}))

	gitCLI(t, "--git-dir", r.Path(), "fsck", "--no-progress")
	assert.Equal(t, "true\n", string(gitCLI(t, "--git-dir", r.Path(), "config", "remote.origin.mirror")))
	assert.Equal(t, "dev\nmain\n", string(gitCLI(t, "--git-dir", r.Path(), "for-each-ref", "--format=%(refname:short)", "refs/heads")))
}
