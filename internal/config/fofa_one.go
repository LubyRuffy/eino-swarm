package config

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/LubyRuffy/eino-swarm/internal/atomicfile"
)

// FOFAOneConfig opts an installation into the desktop sign-in protocol.
// Both trust anchors are loaded at startup. The UI cannot redirect an
// active attempt or a saved session by changing ordinary gateway settings.
type FOFAOneConfig struct {
	APIOrigin string `yaml:"api_origin" json:"api_origin"`
	WebOrigin string `yaml:"web_origin" json:"web_origin"`
}

func (o FOFAOneConfig) Enabled() bool { return o != (FOFAOneConfig{}) }

func (c *Config) validateOne() error {
	if !c.FOFAOne.Enabled() {
		return nil
	}
	if !c.Product.FOFA() || c.Remote.AuthMode == RemoteAuthIndependent {
		return errors.New("config: fofa_one requires account mode and the gateway product")
	}
	for _, raw := range []string{c.FOFAOne.APIOrigin, c.FOFAOne.WebOrigin} {
		origin, err := RemoteOrigin(raw)
		u, parseErr := url.Parse(raw)
		if err != nil || parseErr != nil || origin != raw || u.Scheme != "https" || u.Hostname() == "" || strings.ContainsAny(raw, "?#%") {
			return errors.New("config: fofa_one requires two canonical HTTPS origins")
		}
		if port := u.Port(); port != "" {
			n, err := strconv.ParseUint(port, 10, 16)
			if err != nil || n == 0 {
				return errors.New("config: invalid fofa_one port")
			}
		}
	}
	return nil
}

// OneSession is private to the desktop backend. Never embed it in Config,
// a public status, a gateway credential or a diagnostic event.
type OneSession struct {
	Token     string    `json:"session_token"`
	ExpiresAt time.Time `json:"expires_at"`
	CASUID    int       `json:"cas_uid"`
	Username  string    `json:"username"`
	APIOrigin string    `json:"api_origin"`
	Revision  string    `json:"session_revision"`
}

// OneOpaque checks the canonical wire representation of a 32-byte proof.
func OneOpaque(s string) bool {
	if len(s) != 43 {
		return false
	}
	b, err := base64.RawURLEncoding.Strict().DecodeString(s)
	return err == nil && len(b) == 32
}

func (c *Config) validOneSession(s OneSession) bool {
	return c.FOFAOne.Enabled() && c.FOFAOne.APIOrigin == s.APIOrigin && s.CASUID > 0 &&
		s.ExpiresAt.After(time.Now()) && OneOpaque(s.Token) && OneOpaque(s.Revision) && s.Token != s.Revision
}

const OneSessionFile = "fofa-one-session.json"

func (c *Config) oneSessionPath() string {
	return filepath.Join(c.RemoteDir(), OneSessionFile)
}

func (c *Config) ReadOneSession() (OneSession, error) {
	var session OneSession
	if c.dataDir == "" {
		return session, errors.New("remote: no private directory")
	}
	if _, err := os.Lstat(c.RemoteDir()); os.IsNotExist(err) {
		return session, nil
	}
	if err := c.privateRemoteDirectory(); err != nil {
		return session, err
	}
	raw, err := privateRemoteRead(c.oneSessionPath())
	if os.IsNotExist(err) {
		return session, nil
	}
	if err != nil {
		return session, err
	}
	if json.Unmarshal(raw, &session) != nil || !c.validOneSession(session) {
		return OneSession{}, nil
	}
	return session, nil
}

func (c *Config) WriteOneSession(session OneSession) error {
	if c.dataDir == "" || !c.validOneSession(session) {
		return errors.New("remote: invalid desktop session")
	}
	raw, err := json.Marshal(session)
	if err != nil || len(raw) > 16<<10 {
		return errors.New("remote: invalid desktop record")
	}
	return c.writeRemoteRecord(c.oneSessionPath(), raw)
}

// RemoveOneSession never removes the device identity or any unrelated token.
func (c *Config) RemoveOneSession() error {
	if c.dataDir == "" {
		return errors.New("remote: no private directory")
	}
	if _, err := os.Lstat(c.RemoteDir()); os.IsNotExist(err) {
		return nil
	}
	if err := c.privateRemoteDirectory(); err != nil {
		return err
	}
	path := c.oneSessionPath()
	info, err := os.Lstat(path)
	if os.IsNotExist(err) {
		return atomicfile.SyncDir(c.RemoteDir())
	}
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("remote: unexpected desktop record")
	}
	if err := os.Remove(path); err != nil {
		return err
	}
	return atomicfile.SyncDir(c.RemoteDir())
}
