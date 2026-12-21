package vicent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net"
	"net/http"
	"strings"
	"time"
)

// client calls Vicent's /api/brine (the bridge contract): only Brine's
// server does, through the container (never a browser: the proxy answers
// 404 there). Every call carries this run's secret.
type client struct {
	dial   func(ctx context.Context) (net.Conn, error)
	secret func() string
}

// ErrOldVicent: this Vicent predates the bridge.
var ErrOldVicent = errors.New("this Vicent is too old for this: update Vicent to use it")

// apiError is an answer of Vicent's that is not a success.
type apiError struct {
	Code   int
	Body   []byte
	Reason string
}

func (e *apiError) Error() string {
	var b struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(e.Body, &b)
	msg := b.Error
	if msg == "" {
		msg = strings.TrimSpace(string(bytes.ToValidUTF8(e.Body, nil)))
	}
	if len(msg) > 300 {
		msg = msg[:300]
	}
	if msg == "" {
		msg = http.StatusText(e.Code)
	}
	return fmt.Sprintf("Vicent answered %d: %s", e.Code, msg)
}

func (c *client) http() *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext:           func(ctx context.Context, _, _ string) (net.Conn, error) { return c.dial(ctx) },
		DisableKeepAlives:     true,
		DisableCompression:    true,
		ResponseHeaderTimeout: 2 * time.Minute,
	}}
}

// do sends one call; the answer's body is read up to max bytes.
func (c *client) do(ctx context.Context, method, path string, body io.Reader, ctype string, max int64) (*http.Response, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, method, "http://127.0.0.1:7633"+path, body)
	if err != nil {
		return nil, nil, err
	}
	req.Host = "127.0.0.1:7633"
	if ctype != "" {
		req.Header.Set("Content-Type", ctype)
	}
	req.Header.Set("X-Vicent-Embed", c.secret())
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, nil, fmt.Errorf("reaching Vicent: %w", err)
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return resp, nil, fmt.Errorf("reading Vicent's answer: %w", err)
	}
	if int64(len(b)) > max {
		return resp, nil, errors.New("Vicent's answer is too large")
	}
	return resp, b, nil
}

const jsonMax = 1 << 20

// call sends JSON (or nothing) and reads JSON into out. Codes other than
// want are an *apiError.
func (c *client) call(ctx context.Context, method, path string, in, out any, want ...int) (int, error) {
	var body io.Reader
	ctype := ""
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body, ctype = bytes.NewReader(b), "application/json"
	}
	resp, b, err := c.do(ctx, method, path, body, ctype, jsonMax)
	if err != nil {
		return 0, err
	}
	ok := false
	for _, w := range want {
		ok = ok || resp.StatusCode == w
	}
	if !ok {
		return resp.StatusCode, &apiError{Code: resp.StatusCode, Body: b}
	}
	if out != nil && len(b) > 0 {
		if err := json.Unmarshal(b, out); err != nil {
			return resp.StatusCode, fmt.Errorf("Vicent's answer: %w", err)
		}
	}
	return resp.StatusCode, nil
}

// version checks that Vicent has the bridge.
func (c *client) version(ctx context.Context) error {
	var v struct {
		API int `json:"api"`
	}
	code, err := c.call(ctx, "GET", "/api/brine", nil, &v, 200)
	if code == http.StatusNotFound || (err == nil && v.API < 1) {
		return ErrOldVicent
	}
	return err
}

// projectMeta is the "meta" part of a new copy.
type projectMeta struct {
	Link    string   `json:"link"`
	Name    string   `json:"name"`
	Session string   `json:"session"`
	Base    string   `json:"base"`
	Dir     string   `json:"dir"`
	Paths   []string `json:"paths"`
	Missing []string `json:"missing"`
	Replace bool     `json:"replace"`
}

// created is Vicent's answer to a copy, or to one refused for unsent changes.
type created struct {
	Code  string   `json:"code,omitempty"`
	ID    string   `json:"id"`
	Path  string   `json:"path"`
	Files []string `json:"files,omitempty"`
}

// extraPart is one more part after the bundle (stills).
type extraPart struct {
	name, ctype string
	body        []byte
}

func (c *client) create(ctx context.Context, meta projectMeta, bundle []byte, extra ...extraPart) (created, int, error) {
	var b bytes.Buffer
	mw := multipart.NewWriter(&b)
	m, err := json.Marshal(meta)
	if err != nil {
		return created{}, 0, err
	}
	for _, p := range append([]extraPart{{"meta", "application/json", m}, {"bundle", "application/x-git-bundle", bundle}}, extra...) {
		h := make(map[string][]string)
		h["Content-Disposition"] = []string{fmt.Sprintf(`form-data; name=%q; filename=%q`, p.name, p.name)}
		h["Content-Type"] = []string{p.ctype}
		if p.name == "meta" {
			h["Content-Disposition"] = []string{`form-data; name="meta"`}
		}
		w, err := mw.CreatePart(h)
		if err != nil {
			return created{}, 0, err
		}
		if _, err := w.Write(p.body); err != nil {
			return created{}, 0, err
		}
	}
	if err := mw.Close(); err != nil {
		return created{}, 0, err
	}
	resp, body, err := c.do(ctx, "POST", "/api/brine/projects", &b, mw.FormDataContentType(), jsonMax)
	if err != nil {
		return created{}, 0, err
	}
	var out created
	switch resp.StatusCode {
	case 200, 201, 409:
		if err := json.Unmarshal(body, &out); err != nil {
			return created{}, resp.StatusCode, &apiError{Code: resp.StatusCode, Body: body}
		}
		if resp.StatusCode == 409 && out.Code != "unsent" {
			return created{}, 409, &apiError{Code: 409, Body: body}
		}
		return out, resp.StatusCode, nil
	}
	return created{}, resp.StatusCode, &apiError{Code: resp.StatusCode, Body: body}
}

// ProjectState is GET /api/brine/projects/{id}.
type ProjectState struct {
	ID      string `json:"id"`
	Link    string `json:"link"`
	Session string `json:"session"`
	Base    string `json:"base"`
	Head    string `json:"head"`
	Busy    bool   `json:"busy"`
	Dev     struct {
		State   string `json:"state"`
		Message string `json:"message,omitempty"`
	} `json:"dev"`
	Unsent struct {
		Files     int `json:"files"`
		Additions int `json:"additions"`
		Deletions int `json:"deletions"`
	} `json:"unsent"`
	Frames []FrameState `json:"frames"`
	Run    *RunState    `json:"run,omitempty"`
}

// RunState is Vicent's work on a project. State "limit": the CLI it used
// reached its usage limit; CLI is which, ResetsAt when it works again
// (unix ms, 0 unknown). Said is that in plain words, from Brine.
type RunState struct {
	ID       string `json:"id"`
	State    string `json:"state"`
	Reply    string `json:"reply,omitempty"`
	CLI      string `json:"cli,omitempty"`
	ResetsAt int64  `json:"resets_at,omitempty"`
	Said     string `json:"said,omitempty"`
}

// words says a run at a usage limit in plain words ("" otherwise); times
// in UTC.
func (r *RunState) words() string {
	if r == nil || r.State != "limit" {
		return ""
	}
	who := cliNames[r.CLI]
	if who == "" {
		who = "The account Vicent uses"
	}
	s := who + " reached its usage limit, so Vicent stopped this work."
	if r.ResetsAt > 0 {
		t := time.UnixMilli(r.ResetsAt).UTC()
		s += " It works again at " + t.Format("15:04 UTC, Jan 2") + "."
	} else {
		s += " When it works again is not known."
	}
	return s + " Vicent can go on with another connected account, chosen in Vicent."
}

// FrameState is a screen in a project.
type FrameState struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	Path string `json:"path"`
	// View: live, sample or still (contract v1.1); Reason in plain words.
	View   string `json:"view,omitempty"`
	Reason string `json:"reason,omitempty"`
	// Still: Vicent has a picture of it (PUT …/frames/{fid}/still).
	Still bool `json:"still"`
	// Width and Height: the frame's size in Vicent's canvas (0: unknown).
	Width  int `json:"width,omitempty"`
	Height int `json:"height,omitempty"`
}

func (c *client) project(ctx context.Context, id string) (p ProjectState, err error) {
	defer func() {
		if p.Run != nil {
			p.Run.Said = p.Run.words()
		}
	}()
	_, err = c.call(ctx, "GET", "/api/brine/projects/"+id, nil, &p, 200)
	return p, err
}

// bundle is base..head, or nil when nothing changed.
func (c *client) bundle(ctx context.Context, id string, max int64) ([]byte, string, error) {
	resp, b, err := c.do(ctx, "GET", "/api/brine/projects/"+id+"/bundle", nil, "", max)
	if err != nil {
		return nil, "", err
	}
	switch resp.StatusCode {
	case 204:
		return nil, "", nil
	case 200:
		return b, strings.TrimSpace(resp.Header.Get("X-Vicent-Head")), nil
	}
	return nil, "", &apiError{Code: resp.StatusCode, Body: b}
}

func (c *client) returned(ctx context.Context, id, head string) error {
	_, err := c.call(ctx, "POST", "/api/brine/projects/"+id+"/returned", map[string]string{"head": head}, nil, 200, 204)
	return err
}

// undone tells Vicent an accepted head was undone in the session: its base
// goes back to before that acceptance.
func (c *client) undone(ctx context.Context, id, head string) error {
	_, err := c.call(ctx, "POST", "/api/brine/projects/"+id+"/undone", map[string]string{"head": head}, nil, 200, 204)
	return err
}

func (c *client) frame(ctx context.Context, id, name, path string) (FrameState, error) {
	var f FrameState
	_, err := c.call(ctx, "POST", "/api/brine/projects/"+id+"/frames", map[string]string{"name": name, "path": path}, &f, 200, 201)
	return f, err
}

// ErrBusy409 is an ask while Vicent is already at work on the project.
var errVicentBusy = errors.New("Vicent is still working on the last request in this project: wait for it, or cancel it")

func (c *client) ask(ctx context.Context, id, text, frame string) (string, error) {
	var r struct {
		Run string `json:"run"`
	}
	code, err := c.call(ctx, "POST", "/api/brine/projects/"+id+"/ask", map[string]string{"text": text, "frame": frame}, &r, 202, 200)
	if code == http.StatusConflict {
		return "", errVicentBusy
	}
	return r.Run, err
}

func (c *client) cancel(ctx context.Context, id string) error {
	_, err := c.call(ctx, "POST", "/api/brine/projects/"+id+"/cancel", nil, nil, 200, 202, 204)
	return err
}

var pngMagic = []byte("\x89PNG\r\n\x1a\n")

func (c *client) shot(ctx context.Context, id, frame string) ([]byte, error) {
	resp, b, err := c.do(ctx, "GET", "/api/brine/projects/"+id+"/frames/"+frame+"/shot", nil, "", 10<<20)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != 200 {
		return nil, &apiError{Code: resp.StatusCode, Body: b}
	}
	if !bytes.HasPrefix(b, pngMagic) {
		return nil, errors.New("Vicent's picture is not a PNG")
	}
	return b, nil
}

// env gives the project's dev server the app's settings (contract v1.1).
// Its error never carries Vicent's answer: it could echo a value.
func (c *client) env(ctx context.Context, id string, vars map[string]string) error {
	if vars == nil {
		vars = map[string]string{}
	}
	b, err := json.Marshal(map[string]any{"vars": vars})
	if err != nil {
		return errors.New("the settings could not be encoded")
	}
	resp, _, err := c.do(ctx, "POST", "/api/brine/projects/"+id+"/env", bytes.NewReader(b), "application/json", jsonMax)
	if err != nil {
		return errors.New("Vicent could not be reached")
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("Vicent answered %d", resp.StatusCode)
	}
	return nil
}
