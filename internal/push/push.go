// Package push sends Web Push notifications (RFC 8030/8291/8292) straight
// to the browser vendors' push services. Payloads are end-to-end encrypted:
// the push service sees only ciphertext.
package push

import (
	"context"
	"crypto/ecdh"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	webpush "github.com/SherClockHolmes/webpush-go"

	"github.com/parsadotsh/session-gate/internal/store"
)

// Subscription is a browser push subscription (PushSubscription.toJSON()).
type Subscription struct {
	Endpoint string `json:"endpoint"`
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	// Device is a short description for the owner, e.g. "iPhone".
	Device    string    `json:"device"`
	CreatedAt time.Time `json:"created_at"`
}

// ID identifies a subscription by its endpoint.
func (s Subscription) ID() string {
	h := sha256.Sum256([]byte(s.Endpoint))
	return hex.EncodeToString(h[:12])
}

// allowedHosts are the push services of current browsers. Restricting
// endpoints keeps a stored subscription from turning the binary into a
// request forwarder. (Suffix match.)
var allowedHosts = []string{
	".push.apple.com",            // Safari, iOS/iPadOS web apps
	"fcm.googleapis.com",         // Chrome, Edge on Android, Brave, …
	".push.services.mozilla.com", // Firefox
	".notify.windows.com",        // Edge on Windows
	"android.googleapis.com",     // legacy Chrome endpoints
	"updates.push.services.mozilla.com",
}

// Validate checks that the subscription is complete and points at a known
// push service.
func (s Subscription) Validate() error {
	u, err := url.Parse(s.Endpoint)
	if err != nil || u.Scheme != "https" || u.Host == "" {
		return errors.New("push endpoint must be an https URL")
	}
	host := u.Hostname()
	ok := false
	for _, h := range allowedHosts {
		if host == strings.TrimPrefix(h, ".") || strings.HasSuffix(host, h) {
			ok = true
			break
		}
	}
	if !ok {
		return fmt.Errorf("unsupported push service %q", host)
	}
	if s.Keys.P256dh == "" || s.Keys.Auth == "" {
		return errors.New("push subscription is missing its keys")
	}
	return nil
}

// Message is the payload delivered to the service worker.
type Message struct {
	Type   string `json:"type"` // "request" or "test"
	ID     string `json:"id,omitempty"`
	Code   string `json:"code,omitempty"`
	Reason string `json:"reason,omitempty"`
	Title  string `json:"title"`
	Body   string `json:"body"`
}

// Sender sends notifications to every stored subscription.
type Sender struct {
	db         *store.DB
	logger     *slog.Logger
	privateKey string
	publicKey  string
	subscriber string
	client     *http.Client
}

// NewVAPIDKey returns a new VAPID private key (base64url, as webpush-go uses).
func NewVAPIDKey() (string, error) {
	priv, _, err := webpush.GenerateVAPIDKeys()
	return priv, err
}

// NewSender returns a sender. subscriber identifies the sender to push
// services in the VAPID JWT; we use the approval page origin rather than an
// email address.
func NewSender(db *store.DB, logger *slog.Logger, vapidPrivateKey, subscriber string) (*Sender, error) {
	pub, err := publicKeyFor(vapidPrivateKey)
	if err != nil {
		return nil, fmt.Errorf("VAPID key: %w", err)
	}
	return &Sender{
		db: db, logger: logger, privateKey: vapidPrivateKey, publicKey: pub, subscriber: subscriber,
		client: &http.Client{Timeout: 15 * time.Second},
	}, nil
}

// PublicKey is the VAPID application server key for PushManager.subscribe.
func (s *Sender) PublicKey() string { return s.publicKey }

// SetSubscriber updates the VAPID subject (e.g. once the public hostname is known).
func (s *Sender) SetSubscriber(sub string) { s.subscriber = sub }

func publicKeyFor(priv string) (string, error) {
	d, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(priv, "="))
	if err != nil {
		return "", err
	}
	k, err := ecdh.P256().NewPrivateKey(d)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(k.PublicKey().Bytes()), nil
}

// Add stores a subscription.
func (s *Sender) Add(sub Subscription) error {
	if err := sub.Validate(); err != nil {
		return err
	}
	if sub.CreatedAt.IsZero() {
		sub.CreatedAt = time.Now()
	}
	return s.db.Put(store.KindPushSub, sub.ID(), sub)
}

// Remove deletes a subscription.
func (s *Sender) Remove(id string) error { return s.db.Delete(store.KindPushSub, id) }

// List returns all subscriptions.
func (s *Sender) List() ([]Subscription, error) {
	m, err := store.List[Subscription](s.db, store.KindPushSub)
	if err != nil {
		return nil, err
	}
	out := make([]Subscription, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out, nil
}

// Result summarises a send.
type Result struct {
	Sent, Failed, Removed int
}

// Send delivers msg to every subscription. Subscriptions the push service
// reports as gone (404/410) are deleted.
func (s *Sender) Send(ctx context.Context, msg Message, ttl time.Duration) (Result, error) {
	subs, err := s.List()
	if err != nil {
		return Result{}, err
	}
	payload, _ := json.Marshal(msg)
	var mu sync.Mutex
	var res Result
	var wg sync.WaitGroup
	for _, sub := range subs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ws := &webpush.Subscription{Endpoint: sub.Endpoint, Keys: webpush.Keys{P256dh: sub.Keys.P256dh, Auth: sub.Keys.Auth}}
			resp, err := webpush.SendNotificationWithContext(ctx, payload, ws, &webpush.Options{
				HTTPClient:      s.client,
				Subscriber:      s.subscriber,
				VAPIDPublicKey:  s.publicKey,
				VAPIDPrivateKey: s.privateKey,
				TTL:             int(ttl.Seconds()),
				Urgency:         webpush.UrgencyHigh,
			})
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				res.Failed++
				s.logger.Warn("push send failed", "device", sub.Device, "err", err)
				return
			}
			defer resp.Body.Close()
			switch {
			case resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusGone:
				res.Removed++
				if err := s.Remove(sub.ID()); err != nil {
					s.logger.Warn("removing expired push subscription", "err", err)
				}
			case resp.StatusCode >= 300:
				res.Failed++
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
				s.logger.Warn("push service rejected notification", "device", sub.Device, "status", resp.StatusCode, "body", string(body))
			default:
				res.Sent++
			}
		}()
	}
	wg.Wait()
	return res, nil
}
