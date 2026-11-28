package githubapp

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"html/template"
	"maps"
	"net"
	"net/http"
	"net/url"
	"sync/atomic"
	"time"
)

const callbackPath = "/callback"

// flow is one run of GitHub's manifest flow: the loopback listener that
// serves the page submitting the manifest to GitHub and takes GitHub's
// redirect with the one-time code, once.
type flow struct {
	// local is the listener's base URL, http://127.0.0.1:<port>.
	local string
	state string
	page  []byte
	srv   *http.Server
	// codes carries the redirect's code to the command, fails a redirect
	// the callback refused; next carries the command's outcome back, where
	// the callback sends the browser on.
	codes chan string
	fails chan error
	next  chan outcome
	taken atomic.Bool
}

// outcome is where the callback sends the browser after the conversion:
// the installation page, or the failure's page.
type outcome struct {
	installURL string
	err        error
}

// startFlow binds the loopback listener and serves the page that submits
// d's manifest, with the listener's callback as its redirect URL and a
// fresh state, to GitHub's page for a new App of d.Org. The listener is
// bound before the page exists; stop closes it.
func startFlow(web string, d Declaration) (*flow, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	state, err := nonce()
	if err != nil {
		_ = l.Close()
		return nil, err
	}
	f := &flow{
		local: "http://" + l.Addr().String(),
		state: state,
		codes: make(chan string, 1),
		fails: make(chan error, 1),
		next:  make(chan outcome, 1),
	}
	manifest := maps.Clone(d.Manifest)
	manifest["redirect_url"] = f.local + callbackPath
	raw, err := json.MarshalIndent(manifest, "", "  ")
	if err != nil {
		_ = l.Close()
		return nil, err
	}
	var page bytes.Buffer
	err = manifestPage.Execute(&page, map[string]string{
		"Name":     d.Name,
		"Source":   d.Source,
		"Action":   web + "organizations/" + url.PathEscape(d.Org) + "/settings/apps/new?state=" + url.QueryEscape(state),
		"Manifest": string(raw),
	})
	if err != nil {
		_ = l.Close()
		return nil, err
	}
	f.page = page.Bytes()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write(f.page)
	})
	mux.HandleFunc("GET "+callbackPath, f.callback)
	f.srv = &http.Server{Handler: mux, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = f.srv.Serve(l) }()
	return f, nil
}

// stop lets a callback in flight answer the browser, then closes the
// listener.
func (f *flow) stop() {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if f.srv.Shutdown(ctx) != nil {
		_ = f.srv.Close()
	}
}

// await waits up to timeout for GitHub's redirect with the code.
func (f *flow) await(ctx context.Context, timeout time.Duration, timedOut func() error) (string, error) {
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case code := <-f.codes:
		return code, nil
	case err := <-f.fails:
		return "", err
	case <-t.C:
		return "", timedOut()
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// finish sends the browser on: to installURL, or to the failure's page.
func (f *flow) finish(installURL string, err error) {
	select {
	case f.next <- outcome{installURL: installURL, err: err}:
	default:
	}
}

// callback takes GitHub's redirect once: its state must be this run's and
// it must carry a code. It then waits for the command's outcome and sends
// the browser on to the installation page.
func (f *flow) callback(w http.ResponseWriter, r *http.Request) {
	if !f.taken.CompareAndSwap(false, true) {
		http.Error(w, "devctl took GitHub's redirect already.", http.StatusConflict)
		return
	}
	q := r.URL.Query()
	if q.Get("state") != f.state {
		http.Error(w, "devctl refused this redirect: its state is not this run's. Nothing was written.", http.StatusBadRequest)
		f.fails <- refusal("GitHub's redirect carries another state than this run's: refused, nothing written. If you clicked Create on GitHub, delete that App on its settings page (Advanced, Delete GitHub App) and run again")
		return
	}
	code := q.Get("code")
	if code == "" {
		http.Error(w, "devctl refused this redirect: it carries no code. Nothing was written.", http.StatusBadRequest)
		f.fails <- refusal("GitHub's redirect carries no code: refused, nothing written")
		return
	}
	f.codes <- code
	select {
	case out := <-f.next:
		if out.err != nil {
			http.Error(w, "devctl could not finish the App: the terminal says why.", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, out.installURL, http.StatusFound)
	case <-r.Context().Done():
	}
}

// nonce is a state: 32 random bytes, URL-safe.
func nonce() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// manifestPage submits the manifest to GitHub by itself; the button is for
// a browser without scripts.
var manifestPage = template.Must(template.New("manifest").Parse(`<!doctype html>
<meta charset="utf-8">
<title>devctl: create the GitHub App {{.Name}}</title>
<body style="font: 16px system-ui, sans-serif; margin: 3em; max-width: 60em">
<form method="post" action="{{.Action}}">
<p>devctl submits the manifest of the App <b>{{.Name}}</b>, declared in <code>{{.Source}}</code>, to GitHub.
On GitHub's page, click <b>Create GitHub App</b>.</p>
<p><textarea name="manifest" rows="24" cols="100" readonly>{{.Manifest}}</textarea></p>
<p><button type="submit">Continue to GitHub</button></p>
</form>
<script>document.forms[0].submit()</script>
`))
