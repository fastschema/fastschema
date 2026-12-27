package plugins

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/fastschema/fastschema/pkg/outbound"
	"github.com/fastschema/qjs"
)

const maxFetchRedirects = 10

//go:embed fetch.js
var fetchScript string

// fetchRequest is what the script passes to Go, together with the body.
type fetchRequest struct {
	ID       int64       `json:"id"`
	URL      string      `json:"url"`
	Method   string      `json:"method"`
	Headers  [][2]string `json:"headers"`
	Redirect string      `json:"redirect"`
	Timeout  int64       `json:"timeout"` // milliseconds, 0 for none

	body    []byte
	hasBody bool
	isText  bool
}

// fetchResponse has either an error, with the name of its class, or the other fields.
type fetchResponse struct {
	Error      string      `json:"error,omitempty"`
	Name       string      `json:"name,omitempty"`
	Status     int         `json:"status"`
	StatusText string      `json:"statusText"`
	URL        string      `json:"url"`
	Redirected bool        `json:"redirected"`
	Headers    [][2]string `json:"headers"`

	body []byte
}

// setFetch adds fetch and AbortController to the globals of the runtime.
func (r *pluginRuntime) setFetch() error {
	ctx := r.Context()
	create, err := ctx.Eval("fetch.js", qjs.Code(strings.TrimRight(fetchScript, ";\n")))
	if err != nil {
		return err
	}
	defer create.Free()

	args := []*qjs.Value{
		ctx.Function(r.startFetch, true),
		ctx.Function(r.withCall((*call).stop)),
		ctx.Function(r.withCall((*call).finish)),
		ctx.Function(decodeText),
	}
	defer func() {
		for _, arg := range args {
			arg.Free()
		}
	}()

	result, err := ctx.Invoke(create, ctx.Global(), args...)
	if err != nil {
		return err
	}
	result.Free()

	return nil
}

// withCall returns a JavaScript function that has the ID of a request as its argument.
func (r *pluginRuntime) withCall(run func(c *call, id int64)) func(*qjs.This) (*qjs.Value, error) {
	return func(this *qjs.This) (*qjs.Value, error) {
		if args := this.Args(); len(args) > 0 {
			if call := r.call.Load(); call != nil {
				run(call, args[0].Int64())
			}
		}

		return nil, nil
	}
}

// decodeText returns the text of an ArrayBuffer.
func decodeText(this *qjs.This) (*qjs.Value, error) {
	if len(this.Args()) == 0 {
		return nil, errors.New("no data")
	}

	data := this.Args()[0]
	defer data.Free()
	text := strings.TrimPrefix(string(data.ToByteArray()), "\uFEFF")

	return this.Context().NewString(strings.ToValidUTF8(text, "\uFFFD")), nil
}

// startFetch starts a request in another goroutine, which settles the promise.
func (r *pluginRuntime) startFetch(this *qjs.This) (*qjs.Value, error) {
	request, err := parseFetchRequest(this.Args())
	if err != nil {
		return nil, err
	}

	respond := func(response *fetchResponse) {
		// The runtime can be stopped at any time, for example by std.exit.
		defer func() { _ = recover() }()

		text, err := json.Marshal(response)
		if err != nil {
			return
		}

		result := this.Context().NewObject()
		defer result.Free()
		result.SetPropertyStr("response", this.Context().NewString(string(text)))
		result.SetPropertyStr("body", this.Context().NewArrayBuffer(response.body))
		_ = this.Promise().Resolve(result)
	}

	call := r.call.Load()
	if call == nil {
		respond(newFetchError(errNoCall))
		return nil, nil
	}

	err = call.start(request.ID, func(ctx context.Context) {
		select {
		case call.slots <- struct{}{}:
			defer func() { <-call.slots }()
		case <-ctx.Done():
		}

		response, err := r.plugin.fetch(ctx, request)
		if err != nil {
			response = newFetchError(err)
		}
		respond(response)
	})
	if err != nil {
		respond(newFetchError(err))
	}

	return nil, nil
}

func parseFetchRequest(args []*qjs.Value) (*fetchRequest, error) {
	if len(args) < 2 {
		return nil, errors.New("fetch: invalid arguments")
	}

	request := &fetchRequest{}
	if err := json.Unmarshal([]byte(args[0].String()), request); err != nil {
		return nil, errors.New("fetch: invalid arguments")
	}

	body := args[1]
	defer body.Free()
	request.isText = body.IsString()
	request.hasBody = !body.IsUndefined()
	switch {
	case request.isText:
		request.body = []byte(body.String())
	case request.hasBody:
		request.body = body.ToByteArray()
	}

	return request, nil
}

func newFetchError(err error) *fetchResponse {
	name := "TypeError"
	if errors.Is(err, context.DeadlineExceeded) {
		name = "TimeoutError"
	} else if errors.Is(err, context.Canceled) {
		name = "AbortError"
	}

	return &fetchResponse{Error: err.Error(), Name: name}
}

// fetch sends the request and reads the whole response. The errors do not have the
// path or the query of the URL.
func (p *Plugin) fetch(ctx context.Context, request *fetchRequest) (*fetchResponse, error) {
	if len(p.access.fetchHosts) == 0 {
		return nil, errFetchOff
	}

	req, err := request.httpRequest(ctx)
	if err != nil {
		return nil, err
	}

	options := outbound.Options{
		Timeout:         p.access.fetchTimeout,
		MaxResponseSize: p.access.fetchMaxSize,
		CheckURL:        p.access.checkURL,
	}
	if timeout := time.Duration(request.Timeout) * time.Millisecond; timeout > 0 {
		options.Timeout = min(options.Timeout, timeout)
	}
	if request.Redirect == "follow" {
		options.MaxRedirects = maxFetchRedirects
	}

	res, err := p.outbound.Do(req, options)
	if err != nil {
		return nil, err
	}
	defer res.Body.Close()

	if request.Redirect == "error" && isRedirect(res.StatusCode) {
		return nil, fmt.Errorf("request to %s failed: the response is a redirect", req.URL.Hostname())
	}

	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}

	finalURL := *res.Request.URL
	finalURL.Fragment, finalURL.RawFragment = "", ""
	response := &fetchResponse{
		Status:     res.StatusCode,
		StatusText: strings.TrimSpace(strings.TrimPrefix(res.Status, fmt.Sprint(res.StatusCode))),
		URL:        finalURL.String(),
		Redirected: res.Request.Response != nil,
		Headers:    [][2]string{},
		body:       body,
	}
	for name, values := range res.Header {
		for _, value := range values {
			response.Headers = append(response.Headers, [2]string{name, value})
		}
	}

	return response, nil
}

// controlledHeaders are set by the client. Like in browsers, scripts can not set them.
var controlledHeaders = []string{
	"Accept-Encoding", "Connection", "Content-Length", "Expect", "Host", "Keep-Alive", "Te", "Trailer",
	"Transfer-Encoding", "Upgrade",
}

func (r *fetchRequest) httpRequest(ctx context.Context) (*http.Request, error) {
	if !slices.Contains([]string{"follow", "error", "manual"}, r.Redirect) {
		return nil, errors.New("fetch: redirect must be follow, error or manual")
	}

	method := r.Method
	if upper := strings.ToUpper(method); slices.Contains([]string{
		http.MethodDelete, http.MethodGet, http.MethodHead, http.MethodOptions, http.MethodPatch, http.MethodPost, http.MethodPut,
		http.MethodConnect, http.MethodTrace, "TRACK",
	}, upper) {
		method = upper
	}
	if method == http.MethodConnect || method == http.MethodTrace || method == "TRACK" {
		return nil, fmt.Errorf("fetch: the method %s is not allowed", method)
	}
	if r.hasBody && (method == http.MethodGet || method == http.MethodHead) {
		return nil, fmt.Errorf("fetch: a %s request can not have a body", method)
	}

	// The errors of these functions have the URL.
	if _, err := url.Parse(r.URL); err != nil {
		return nil, errors.New("fetch: the URL is not valid")
	}
	req, err := http.NewRequestWithContext(ctx, method, r.URL, nil)
	if err != nil {
		return nil, errors.New("fetch: the method is not valid")
	}
	if r.hasBody {
		req.ContentLength = int64(len(r.body))
		req.GetBody = func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(r.body)), nil }
		req.Body, _ = req.GetBody()
		if len(r.body) == 0 {
			req.Body = http.NoBody
		}
	}

	for _, header := range r.Headers {
		name := http.CanonicalHeaderKey(header[0])
		if slices.Contains(controlledHeaders, name) || strings.HasPrefix(name, "Proxy-") {
			return nil, fmt.Errorf("fetch: the header %s can not be set", header[0])
		}
		req.Header.Add(name, strings.TrimSpace(header[1]))
	}
	if r.isText && req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "text/plain;charset=UTF-8")
	}
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "FastSchema")
	}

	return req, nil
}

func isRedirect(status int) bool {
	switch status {
	case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther,
		http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
		return true
	}

	return false
}
