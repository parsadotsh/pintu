package webapp

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/webauthn"

	"github.com/parsadotsh/session-gate/internal/store"
)

// Passkey is a stored WebAuthn credential.
type Passkey struct {
	Credential webauthn.Credential `json:"credential"`
	Device     string              `json:"device"`
	CreatedAt  time.Time           `json:"created_at"`
	LastUsedAt time.Time           `json:"last_used_at"`
}

// PasskeyInfo is what the UI shows about a passkey.
type PasskeyInfo struct {
	ID         string    `json:"id"`
	Device     string    `json:"device"`
	CreatedAt  time.Time `json:"created_at"`
	LastUsedAt time.Time `json:"last_used_at"`
}

func credID(c webauthn.Credential) string { return base64.RawURLEncoding.EncodeToString(c.ID) }

// owner is the single WebAuthn user.
type owner struct {
	id    []byte
	name  string // shown in password managers next to the passkey
	creds []webauthn.Credential
}

func (o *owner) WebAuthnID() []byte                         { return o.id }
func (o *owner) WebAuthnName() string                       { return o.name }
func (o *owner) WebAuthnDisplayName() string                { return "Pintu" }
func (o *owner) WebAuthnCredentials() []webauthn.Credential { return o.creds }

const settingOwnerID = "webauthn_owner_id"

func (a *App) loadOwner() (*owner, error) {
	var id []byte
	err := a.opts.DB.Get(store.KindSetting, settingOwnerID, &id)
	if errors.Is(err, store.ErrNotFound) {
		id = make([]byte, 32)
		rand.Read(id)
		err = a.opts.DB.Put(store.KindSetting, settingOwnerID, id)
	}
	if err != nil {
		return nil, err
	}
	keys, err := store.List[Passkey](a.opts.DB, store.KindPasskey)
	if err != nil {
		return nil, err
	}
	name := a.opts.ComputerName
	if name == "" {
		name = "Pintu"
	}
	o := &owner{id: id, name: name}
	for _, k := range keys {
		o.creds = append(o.creds, k.Credential)
	}
	return o, nil
}

// Passkeys lists registered passkeys, oldest first.
func (a *App) Passkeys() ([]PasskeyInfo, error) {
	keys, err := store.List[Passkey](a.opts.DB, store.KindPasskey)
	if err != nil {
		return nil, err
	}
	out := make([]PasskeyInfo, 0, len(keys))
	for id, k := range keys {
		out = append(out, PasskeyInfo{ID: id, Device: k.Device, CreatedAt: k.CreatedAt, LastUsedAt: k.LastUsedAt})
	}
	slices.SortFunc(out, func(x, y PasskeyInfo) int { return x.CreatedAt.Compare(y.CreatedAt) })
	return out, nil
}

// DeletePasskey removes a passkey.
// DeletePasskey removes a passkey, and signs out the phone page everywhere:
// the device it was on (lost, say) shouldn't stay signed in. Other devices
// sign in again with their own passkey.
func (a *App) DeletePasskey(id string) error {
	if err := a.opts.DB.Delete(store.KindPasskey, id); err != nil {
		return err
	}
	a.SignOutPhones()
	return nil
}

// ---- ceremonies ----

// Actions a passkey assertion can authorise.
const (
	actionSignIn    = "sign_in"    // open the phone page
	actionUnlockApp = "unlock_app" // unlock Pintu for a connected app
	actionApprove   = "approve"
)

type ceremony struct {
	register bool
	data     webauthn.SessionData
	action   string
	target   string
	device   string
	expires  time.Time
}

type ceremonies struct {
	mu sync.Mutex
	m  map[string]*ceremony
}

const (
	ceremonyTTL    = 2 * time.Minute
	maxCeremonies  = 64
	ceremonyIDSize = 18
)

func (c *ceremonies) put(cer *ceremony, now time.Time) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, x := range c.m {
		if now.After(x.expires) {
			delete(c.m, id)
		}
	}
	if len(c.m) >= maxCeremonies {
		// Drop the oldest; legitimate use never has more than a couple open.
		var oldest string
		for id, x := range c.m {
			if oldest == "" || x.expires.Before(c.m[oldest].expires) {
				oldest = id
			}
		}
		delete(c.m, oldest)
	}
	id := randomString(ceremonyIDSize)
	cer.expires = now.Add(ceremonyTTL)
	c.m[id] = cer
	return id
}

// take removes and returns a ceremony: each can be finished at most once.
func (c *ceremonies) take(id string, now time.Time) (*ceremony, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cer, ok := c.m[id]
	delete(c.m, id)
	if !ok || now.After(cer.expires) {
		return nil, false
	}
	return cer, true
}

// boundChallenge derives the WebAuthn challenge from a fresh nonce and the
// action it authorises, so a signature is only ever valid for that action.
func boundChallenge(action, target string) []byte {
	nonce := make([]byte, 32)
	rand.Read(nonce)
	h := sha256.New()
	h.Write(nonce)
	h.Write([]byte("session-gate/webauthn/v1\x00" + action + "\x00" + target))
	return h.Sum(nil)
}

func (a *App) beginRegistration(device, enrollToken string) (*protocol.CredentialCreation, string, error) {
	wa, err := a.webAuthn()
	if err != nil {
		return nil, "", err
	}
	o, err := a.loadOwner()
	if err != nil {
		return nil, "", err
	}
	var exclude []protocol.CredentialDescriptor
	for _, c := range o.creds {
		exclude = append(exclude, c.Descriptor())
	}
	opts, data, err := wa.BeginRegistration(o,
		webauthn.WithAuthenticatorSelection(protocol.AuthenticatorSelection{
			ResidentKey:      protocol.ResidentKeyRequirementPreferred,
			UserVerification: protocol.VerificationRequired,
		}),
		webauthn.WithConveyancePreference(protocol.PreferNoAttestation),
		webauthn.WithExclusions(exclude),
	)
	if err != nil {
		return nil, "", err
	}
	id := a.cer.put(&ceremony{register: true, data: *data, device: device, target: enrollToken}, a.opts.Now())
	return opts, id, nil
}

func (a *App) beginAssertion(action, target string) (*protocol.CredentialAssertion, string, error) {
	wa, err := a.webAuthn()
	if err != nil {
		return nil, "", err
	}
	o, err := a.loadOwner()
	if err != nil {
		return nil, "", err
	}
	if len(o.creds) == 0 {
		return nil, "", errNoPasskeys
	}
	opts, data, err := wa.BeginLogin(o,
		webauthn.WithUserVerification(protocol.VerificationRequired),
		webauthn.WithChallenge(boundChallenge(action, target)),
	)
	if err != nil {
		return nil, "", err
	}
	id := a.cer.put(&ceremony{data: *data, action: action, target: target}, a.opts.Now())
	return opts, id, nil
}

var errNoPasskeys = errors.New("no passkey is registered yet; add one in Pintu on your computer")

// deviceName makes a short label from a User-Agent string.
func deviceName(ua string) string {
	var dev string
	switch {
	case strings.Contains(ua, "iPhone"):
		dev = "iPhone"
	case strings.Contains(ua, "iPad"):
		dev = "iPad"
	case strings.Contains(ua, "Android"):
		dev = "Android"
	case strings.Contains(ua, "Macintosh"):
		dev = "Mac"
	case strings.Contains(ua, "Windows"):
		dev = "Windows"
	case strings.Contains(ua, "Linux"):
		dev = "Linux"
	default:
		dev = "Unknown device"
	}
	var br string
	switch {
	case strings.Contains(ua, "Edg/"):
		br = "Edge"
	case strings.Contains(ua, "Firefox/") || strings.Contains(ua, "FxiOS"):
		br = "Firefox"
	case strings.Contains(ua, "Chrome/") || strings.Contains(ua, "CriOS"):
		br = "Chrome"
	case strings.Contains(ua, "Safari/"):
		br = "Safari"
	}
	if br == "" {
		return dev
	}
	return fmt.Sprintf("%s · %s", dev, br)
}

func randomString(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
