package push

import (
	"testing"

	webpush "github.com/SherClockHolmes/webpush-go"
)

func TestPublicKeyDerivation(t *testing.T) {
	priv, pub, err := webpush.GenerateVAPIDKeys()
	if err != nil {
		t.Fatal(err)
	}
	got, err := publicKeyFor(priv)
	if err != nil {
		t.Fatal(err)
	}
	if got != pub {
		t.Fatalf("derived %s, webpush-go says %s", got, pub)
	}
}

func TestValidate(t *testing.T) {
	good := func(endpoint string) Subscription {
		var s Subscription
		s.Endpoint = endpoint
		s.Keys.P256dh, s.Keys.Auth = "k", "a"
		return s
	}
	for _, ep := range []string{
		"https://web.push.apple.com/QGx",
		"https://fcm.googleapis.com/fcm/send/abc",
		"https://updates.push.services.mozilla.com/wpush/v2/x",
		"https://wns2-par02p.notify.windows.com/w/?token=x",
	} {
		if err := good(ep).Validate(); err != nil {
			t.Errorf("%s: %v", ep, err)
		}
	}
	for _, ep := range []string{
		"http://web.push.apple.com/x",
		"https://evil.example/x",
		"https://push.apple.com.evil.example/x",
		"https://169.254.169.254/latest",
		"not a url",
	} {
		if err := good(ep).Validate(); err == nil {
			t.Errorf("%s accepted", ep)
		}
	}
	s := good("https://web.push.apple.com/x")
	s.Keys.Auth = ""
	if s.Validate() == nil {
		t.Error("missing keys accepted")
	}
}
