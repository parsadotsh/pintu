package app

import (
	"errors"
	"fmt"
	"sync"

	"github.com/parsadotsh/session-gate/internal/mcpserver"
	"github.com/parsadotsh/session-gate/internal/secrets"
	"github.com/parsadotsh/session-gate/internal/store"
)

// connector holds the Claude.ai connector settings: the secret MCP path (in
// the database), the authentication mode, and the static key (keychain)
// used by the "key" mode.
type connector struct {
	db      *store.DB
	secrets secrets.Store
	origin  func() string

	mu    sync.RWMutex
	creds mcpserver.Credentials
}

type connectorSetting struct {
	PathSecret string `json:"path_secret"`
	Mode       string `json:"mode"`
}

const settingConnector = "connector"

func loadConnector(db *store.DB, sec secrets.Store, origin func() string) (*connector, error) {
	c := &connector{db: db, secrets: sec, origin: origin}
	var st connectorSetting
	err := db.Get(store.KindSetting, settingConnector, &st)
	if errors.Is(err, store.ErrNotFound) {
		st = connectorSetting{PathSecret: randomSecret(), Mode: mcpserver.ModeOAuth}
		err = db.Put(store.KindSetting, settingConnector, st)
	}
	if err != nil {
		return nil, err
	}
	if !validMode(st.Mode) {
		st.Mode = mcpserver.ModeOAuth
	}
	key, _, err := secrets.GetOrCreate(sec, secrets.ConnectorKey, func() (string, error) { return "sgk_" + randomSecret(), nil })
	if err != nil {
		return nil, err
	}
	c.creds = mcpserver.Credentials{PathSecret: st.PathSecret, Key: key, Mode: st.Mode}
	return c, nil
}

func validMode(m string) bool {
	return m == mcpserver.ModeOAuth || m == mcpserver.ModeKey || m == mcpserver.ModeURL
}

func (c *connector) Credentials() mcpserver.Credentials {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.creds
}

// URL is the MCP endpoint ("" while offline). It is also the OAuth resource.
func (c *connector) URL() string {
	o := c.origin()
	if o == "" {
		return ""
	}
	return o + mcpserver.PathPrefix + c.Credentials().PathSecret
}

func (c *connector) Key() string  { return c.Credentials().Key }
func (c *connector) Mode() string { return c.Credentials().Mode }

func (c *connector) SetMode(mode string) error {
	if !validMode(mode) {
		return fmt.Errorf("unknown connector mode %q", mode)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := c.db.Put(store.KindSetting, settingConnector, connectorSetting{PathSecret: c.creds.PathSecret, Mode: mode}); err != nil {
		return err
	}
	c.creds.Mode = mode
	return nil
}

// Rotate replaces both the secret path and the key. OAuth tokens are bound
// to the old URL and stop working with it.
func (c *connector) Rotate() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := "sgk_" + randomSecret()
	if err := c.secrets.Set(secrets.ConnectorKey, key); err != nil {
		return err
	}
	st := connectorSetting{PathSecret: randomSecret(), Mode: c.creds.Mode}
	if err := c.db.Put(store.KindSetting, settingConnector, st); err != nil {
		return err
	}
	c.creds = mcpserver.Credentials{PathSecret: st.PathSecret, Key: key, Mode: st.Mode}
	return nil
}
