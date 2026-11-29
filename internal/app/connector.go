package app

import (
	"errors"
	"sync"

	"github.com/parsadotsh/session-gate/internal/mcpserver"
	"github.com/parsadotsh/session-gate/internal/secrets"
	"github.com/parsadotsh/session-gate/internal/store"
)

// connector holds the Claude.ai connector credentials: the secret MCP path
// (in the database) and the connector key (in the keychain).
type connector struct {
	db      *store.DB
	secrets secrets.Store
	origin  func() string

	mu    sync.RWMutex
	creds mcpserver.Credentials
}

type connectorSetting struct {
	PathSecret  string `json:"path_secret"`
	KeyRequired bool   `json:"key_required"`
}

const settingConnector = "connector"

func loadConnector(db *store.DB, sec secrets.Store, origin func() string) (*connector, error) {
	c := &connector{db: db, secrets: sec, origin: origin}
	var st connectorSetting
	err := db.Get(store.KindSetting, settingConnector, &st)
	if errors.Is(err, store.ErrNotFound) {
		st = connectorSetting{PathSecret: randomSecret(), KeyRequired: true}
		err = db.Put(store.KindSetting, settingConnector, st)
	}
	if err != nil {
		return nil, err
	}
	key, _, err := secrets.GetOrCreate(sec, secrets.ConnectorKey, func() (string, error) { return "sgk_" + randomSecret(), nil })
	if err != nil {
		return nil, err
	}
	c.creds = mcpserver.Credentials{PathSecret: st.PathSecret, Key: key, KeyRequired: st.KeyRequired}
	return c, nil
}

func (c *connector) Credentials() mcpserver.Credentials {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.creds
}

func (c *connector) URL() string {
	o := c.origin()
	if o == "" {
		return ""
	}
	return o + mcpserver.PathPrefix + c.Credentials().PathSecret
}

func (c *connector) Key() string       { return c.Credentials().Key }
func (c *connector) KeyRequired() bool { return c.Credentials().KeyRequired }

func (c *connector) SetKeyRequired(required bool) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := connectorSetting{PathSecret: c.creds.PathSecret, KeyRequired: required}
	if err := c.db.Put(store.KindSetting, settingConnector, st); err != nil {
		return err
	}
	c.creds.KeyRequired = required
	return nil
}

// Rotate replaces both the secret path and the key.
func (c *connector) Rotate() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	key := "sgk_" + randomSecret()
	if err := c.secrets.Set(secrets.ConnectorKey, key); err != nil {
		return err
	}
	st := connectorSetting{PathSecret: randomSecret(), KeyRequired: c.creds.KeyRequired}
	if err := c.db.Put(store.KindSetting, settingConnector, st); err != nil {
		return err
	}
	c.creds = mcpserver.Credentials{PathSecret: st.PathSecret, Key: key, KeyRequired: st.KeyRequired}
	return nil
}
