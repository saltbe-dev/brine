package saltbe

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"time"
)

// Sign-in by code (OAuth 2.0 Device Authorization Grant, RFC 8628), for a
// Brine that runs on another computer than the browser: the loopback redirect
// of Begin would reach the wrong one. Brine shows a short code, the person
// confirms it on the service's page, and Brine asks for the tokens itself.

const deviceGrant = "urn:ietf:params:oauth:grant-type:device_code"

// Errors.
var (
	ErrNoDevice = errors.New("this Saltbe service does not offer sign-in by code yet; sign in from the computer running Brine")
	ErrExpired  = errors.New("the code expired; start again")
)

var userCodeRe = regexp.MustCompile(`^[A-Z0-9]{2,8}(-[A-Z0-9]{2,8}){0,3}$`)

// DeviceCode is what the person needs to finish a sign-in by code. The
// secret half stays inside Account.
type DeviceCode struct {
	UserCode  string    `json:"user_code"`
	URL       string    `json:"url"`
	ExpiresAt time.Time `json:"expires_at"`
}

type deviceSignIn struct {
	DeviceCode
	cancel context.CancelFunc
}

// BeginDevice starts a sign-in by code and waits for it in the background;
// done is called once with the result (ErrCancelled when it was refused or
// cancelled). One runs at a time: a new one replaces the one before.
func (a *Account) BeginDevice(ctx context.Context, done func(Profile, error)) (DeviceCode, error) {
	if !a.Enabled() {
		return DeviceCode{}, ErrOff
	}
	m, err := a.discover(ctx)
	if err != nil {
		return DeviceCode{}, err
	}
	if m.Device == "" {
		// The service may have learned it since the last look.
		a.metaMu.Lock()
		a.meta = nil
		a.metaMu.Unlock()
		if m, err = a.discover(ctx); err != nil {
			return DeviceCode{}, err
		}
		if m.Device == "" {
			return DeviceCode{}, ErrNoDevice
		}
	}
	var r struct {
		DeviceCode string `json:"device_code"`
		UserCode   string `json:"user_code"`
		URI        string `json:"verification_uri"`
		Complete   string `json:"verification_uri_complete"`
		ExpiresIn  int    `json:"expires_in"`
		Interval   int    `json:"interval"`
	}
	if err := a.postForm(ctx, m.Device, url.Values{"client_id": {a.clientID()}, "scope": {a.scope(ctx)}}, &r); err != nil {
		return DeviceCode{}, err
	}
	link := r.Complete
	if link == "" {
		link = r.URI
	}
	// The browser opens this link, so it stays on the issuer too.
	if err := a.checkEndpoint("verification", link); err != nil {
		return DeviceCode{}, err
	}
	if r.DeviceCode == "" || !userCodeRe.MatchString(r.UserCode) || r.ExpiresIn <= 0 {
		return DeviceCode{}, errors.New("saltbe: the service gave no usable code")
	}
	life := min(time.Duration(r.ExpiresIn)*time.Second, 30*time.Minute)
	interval := time.Duration(r.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second // RFC 8628, section 3.2
	}
	if a.pollEvery > 0 {
		interval = a.pollEvery
	}

	// Outlives the request that started it.
	bg, cancel := context.WithTimeout(context.WithoutCancel(ctx), life)
	d := &deviceSignIn{DeviceCode: DeviceCode{UserCode: r.UserCode, URL: link, ExpiresAt: time.Now().Add(life).UTC()}, cancel: cancel}
	a.mu.Lock()
	before := a.device
	a.device = d
	a.mu.Unlock()
	if before != nil {
		before.cancel()
	}
	go func() {
		defer cancel()
		p, err := a.pollDevice(bg, m, r.DeviceCode, interval)
		a.mu.Lock()
		replaced := a.device != d
		if !replaced {
			a.device = nil
		}
		a.mu.Unlock()
		// The one that replaced it reports for itself.
		if done != nil && !replaced {
			done(p, err)
		}
	}()
	return d.DeviceCode, nil
}

func (a *Account) pollDevice(ctx context.Context, m *metadata, code string, interval time.Duration) (Profile, error) {
	for {
		select {
		case <-ctx.Done():
			return Profile{}, deviceEnd(ctx)
		case <-time.After(interval):
		}
		var t tokenResponse
		err := a.postForm(ctx, m.Token, url.Values{
			"grant_type":  {deviceGrant},
			"device_code": {code},
			"client_id":   {a.clientID()},
		}, &t)
		var oe *oauthError
		switch {
		case err == nil:
			p, err := a.signedIn(ctx, m, t)
			if err != nil && ctx.Err() != nil {
				err = deviceEnd(ctx)
			}
			return p, err
		case ctx.Err() != nil:
			return Profile{}, deviceEnd(ctx)
		case !errors.As(err, &oe):
			// The network or the service had a bad moment: the code is still good.
			if errors.Is(err, ErrRedirect) || errors.Is(err, ErrTooLarge) || errors.Is(err, errNotOnIssuer) {
				return Profile{}, err
			}
		case oe.Code == "authorization_pending", oe.Code == "server_error":
		case oe.Code == "slow_down":
			interval += max(interval, 5*time.Second)
			if a.pollEvery > 0 {
				interval = a.pollEvery
			}
		case oe.Code == "access_denied":
			return Profile{}, ErrCancelled
		case oe.Code == "expired_token":
			return Profile{}, ErrExpired
		default:
			return Profile{}, err
		}
	}
}

func deviceEnd(ctx context.Context) error {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return ErrExpired
	}
	return ErrCancelled
}

// Device is the sign-in by code in progress, if any.
func (a *Account) Device() (DeviceCode, bool) {
	if a == nil {
		return DeviceCode{}, false
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.device == nil {
		return DeviceCode{}, false
	}
	return a.device.DeviceCode, true
}

// CancelDevice stops waiting for a sign-in by code.
func (a *Account) CancelDevice() {
	if a == nil {
		return
	}
	a.mu.Lock()
	d := a.device
	a.mu.Unlock()
	if d != nil {
		d.cancel()
	}
}
