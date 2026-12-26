package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"mime/multipart"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	fhws "github.com/fasthttp/websocket"
	"github.com/valyala/fasthttp"
)

type loader struct {
	url      string
	client   *fasthttp.Client
	admin    string // access tokens
	editor   string
	ids      []string
	filePath string
	created  atomic.Int64
	run      int64 // makes unique values unique for each run
	category string
}

// scenario prepares one request.
type scenario struct {
	name  string
	build func(l *loader, req *fasthttp.Request, i int)
	// max limits the number of clients, for requests that are slow on purpose.
	max int
}

func get(path string, query ...string) func(*loader, *fasthttp.Request, int) {
	values := url.Values{}
	for i := 0; i+1 < len(query); i += 2 {
		values.Set(query[i], query[i+1])
	}
	uri := path + "?" + values.Encode()
	return func(l *loader, req *fasthttp.Request, _ int) { l.request(req, "GET", uri, l.admin, nil) }
}

func (l *loader) request(req *fasthttp.Request, method, path, token string, body any) {
	req.SetRequestURI(l.url + path)
	req.Header.SetMethod(method)
	req.Header.Set("Cookie", "UUID=0")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if body != nil {
		content, err := json.Marshal(body)
		if err != nil {
			panic(err)
		}
		req.Header.SetContentType("application/json")
		req.SetBody(content)
	}
}

func (l *loader) id() string { return l.ids[rand.IntN(len(l.ids))] } //nolint:gosec

func (l *loader) newPost() map[string]any {
	return map[string]any{
		"title": "A new post", "slug": fmt.Sprintf("new-%d-%d", l.run, l.created.Add(1)), "body": strings.Repeat("text ", 100),
		"views": 1, "rating": 1.5, "published": true, "status": "draft", "meta": map[string]any{"a": 1},
		"category": map[string]any{"id": l.category},
	}
}

var scenarios = []scenario{
	{name: "ping", build: get("/api/config/brand")},
	{name: "me", build: get("/api/auth/me")},
	{name: "list", build: get("/api/content/post", "limit", "20")},
	{name: "list-no-count", build: get("/api/content/post", "limit", "20", "count", "false")},
	{name: "list-100", build: get("/api/content/post", "limit", "100")},
	{name: "list-as-user", build: func(l *loader, req *fasthttp.Request, _ int) {
		l.request(req, "GET", "/api/content/post?limit=20", l.editor, nil)
	}},
	{name: "list-gzip", build: func(l *loader, req *fasthttp.Request, _ int) {
		l.request(req, "GET", "/api/content/post?limit=20", l.admin, nil)
		req.Header.Set("Accept-Encoding", "gzip")
	}},
	{name: "list-select", build: get("/api/content/post", "limit", "20", "select", "title,slug,views")},
	{name: "list-filter-sort", build: get("/api/content/post", "limit", "20", "page", "3", "sort", "-views",
		"filter", `{"published":true,"views":{"$gt":5000}}`)},
	{name: "list-like", build: get("/api/content/post", "limit", "20", "filter", `{"title":{"$like":"%magna 99%"}}`)},
	{name: "list-deep-page", build: get("/api/content/post", "limit", "20", "page", "4000")},
	{name: "list-relations", build: get("/api/content/post", "limit", "20", "select", "title,category,tags")},
	{name: "list-filter-relation", build: get("/api/content/post", "limit", "20", "filter", `{"category.name":"category 7"}`)},
	{name: "list-small", build: get("/api/content/category", "limit", "500")},
	{name: "detail", build: func(l *loader, req *fasthttp.Request, _ int) {
		l.request(req, "GET", "/api/content/post/"+l.id(), l.admin, nil)
	}},
	{name: "detail-relations", build: func(l *loader, req *fasthttp.Request, _ int) {
		l.request(req, "GET", "/api/content/post/"+l.id()+"?select=title,category,tags", l.admin, nil)
	}},
	{name: "create", build: func(l *loader, req *fasthttp.Request, _ int) {
		l.request(req, "POST", "/api/content/post", l.admin, l.newPost())
	}},
	{name: "update", build: func(l *loader, req *fasthttp.Request, i int) {
		l.request(req, "PUT", "/api/content/post/"+l.id(), l.admin, map[string]any{"title": fmt.Sprint("changed ", i, l.run)})
	}},
	{name: "delete", build: func(l *loader, req *fasthttp.Request, _ int) {
		// The time to create the record counts for the CPU time and the requests per
		// second, but not for the time of the request.
		record := struct {
			ID string `json:"id"`
		}{}
		_ = l.call(func(req *fasthttp.Request) {
			l.request(req, "POST", "/api/content/post", l.admin, l.newPost())
		}, &record)
		l.request(req, "DELETE", "/api/content/post/"+record.ID, l.admin, nil)
	}},
	{name: "file", build: func(l *loader, req *fasthttp.Request, _ int) { l.request(req, "GET", l.filePath, "", nil) }},
	{name: "upload", build: func(l *loader, req *fasthttp.Request, _ int) { l.uploadRequest(req) }},
	{name: "login", max: 4, build: func(l *loader, req *fasthttp.Request, _ int) {
		l.request(req, "POST", "/api/auth/local/login", "", map[string]any{"login": editorName, "password": userPassword})
	}},
	{name: "plugin-api", build: get("/perf/ping")},
	{name: "plugin-query", build: get("/perf/latest")},
	{name: "plugin-hook", build: func(l *loader, req *fasthttp.Request, _ int) {
		l.request(req, "POST", "/api/content/tag", l.admin, map[string]any{"name": "new"})
	}},
}

func (l *loader) uploadRequest(req *fasthttp.Request) {
	body := &bytes.Buffer{}
	form := multipart.NewWriter(body)
	part, _ := form.CreateFormFile("file", "perf.txt")
	_, _ = part.Write(bytes.Repeat([]byte("0123456789abcdef"), 4096))
	_ = form.Close()

	l.request(req, "POST", "/api/file/upload", l.admin, nil)
	req.Header.SetContentType(form.FormDataContentType())
	req.SetBody(body.Bytes())
}

// call sends one request and returns the data of the answer.
func (l *loader) call(build func(*fasthttp.Request), data any) error {
	req, resp := fasthttp.AcquireRequest(), fasthttp.AcquireResponse()
	build(req)
	if err := l.client.Do(req, resp); err != nil {
		return err
	}
	if resp.StatusCode() != 200 {
		return fmt.Errorf("%s: %d %s", req.URI(), resp.StatusCode(), resp.Body())
	}

	return json.Unmarshal(resp.Body(), &struct {
		Data any `json:"data"`
	}{data})
}

func (l *loader) login(name string) (string, error) {
	tokens := struct {
		Token string `json:"token"`
	}{}
	err := l.call(func(req *fasthttp.Request) {
		l.request(req, "POST", "/api/auth/local/login", "", map[string]any{"login": name, "password": userPassword})
	}, &tokens)
	return tokens.Token, err
}

func (l *loader) prepare() (err error) {
	if l.admin, err = l.login(adminName); err != nil {
		return err
	}
	if l.editor, err = l.login(editorName); err != nil {
		return err
	}

	for page := range 5 {
		list := struct {
			Items []struct {
				ID string `json:"id"`
			} `json:"items"`
		}{}
		uri := fmt.Sprintf("/api/content/post?limit=200&select=id&sort=slug&page=%d", 1+page*50)
		if err := l.call(func(req *fasthttp.Request) { l.request(req, "GET", uri, l.admin, nil) }, &list); err != nil {
			return err
		}
		for _, item := range list.Items {
			l.ids = append(l.ids, item.ID)
		}
	}

	categories := struct {
		Items []struct {
			ID string `json:"id"`
		} `json:"items"`
	}{}
	if err := l.call(func(req *fasthttp.Request) {
		l.request(req, "GET", "/api/content/category?limit=1", l.admin, nil)
	}, &categories); err != nil {
		return err
	}
	l.category = categories.Items[0].ID

	uploaded := struct {
		Success []struct {
			Path string `json:"path"`
			URL  string `json:"url"`
		} `json:"success"`
	}{}
	if err := l.call(l.uploadRequest, &uploaded); err != nil {
		return err
	}
	if len(uploaded.Success) == 0 {
		return errors.New("the file was not uploaded")
	}
	file, err := url.Parse(uploaded.Success[0].URL)
	l.filePath = file.EscapedPath()
	return err
}

// cpuTime returns the CPU time that the process used. It depends less on other
// programs than the time of a request.
func cpuTime(pid int) time.Duration {
	content, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0
	}
	fields := strings.Fields(string(content[bytes.LastIndexByte(content, ')')+1:]))
	user, _ := strconv.Atoi(fields[11])
	system, _ := strconv.Atoi(fields[12])
	return time.Duration(user+system) * 10 * time.Millisecond // 100 ticks per second
}

func memory(pid int, name string) int {
	content, _ := os.ReadFile(fmt.Sprintf("/proc/%d/status", pid))
	match := regexp.MustCompile(name + `:\s+(\d+) kB`).FindSubmatch(content)
	if match == nil {
		return 0
	}
	size, _ := strconv.Atoi(string(match[1]))
	return size * 1024
}

func load(args []string) error {
	flags := flag.NewFlagSet("load", flag.ExitOnError)
	address := flags.String("url", "http://127.0.0.1:8000", "URL of the server")
	pid := flags.Int("pid", 0, "process of the server, to read its CPU time and memory")
	only := flags.String("run", "", "regular expression for the names of the scenarios")
	skip := flags.String("skip", "^plugin", "regular expression for the scenarios to leave out")
	clients := flags.Int("c", 16, "number of clients")
	duration := flags.Duration("d", 3*time.Second, "duration of each scenario")
	_ = flags.Parse(args)

	l := &loader{url: *address, run: time.Now().UnixNano(), client: &fasthttp.Client{MaxConnsPerHost: 4096}}
	if err := l.prepare(); err != nil {
		return err
	}

	wanted, unwanted := regexp.MustCompile(*only), regexp.MustCompile(*skip)
	isWanted := func(name string) bool {
		return wanted.MatchString(name) && (*skip == "" || !unwanted.MatchString(name))
	}
	for _, s := range scenarios {
		if !isWanted(s.name) {
			continue
		}
		count := *clients
		if s.max > 0 {
			count = min(count, s.max)
		}
		if err := l.measure(s, count, *duration, *pid); err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}

	if isWanted("realtime") {
		return l.realtime(200, *duration, *pid)
	}
	return nil
}

func (l *loader) measure(s scenario, clients int, duration time.Duration, pid int) error {
	run := func(duration time.Duration) ([]time.Duration, error) {
		var wg sync.WaitGroup
		results := make([][]time.Duration, clients)
		failures := make([]error, clients)
		end := time.Now().Add(duration)
		for client := range clients {
			wg.Go(func() {
				req, resp := fasthttp.AcquireRequest(), fasthttp.AcquireResponse()
				for i := 0; time.Now().Before(end); i++ {
					req.Reset()
					s.build(l, req, i)
					start := time.Now()
					if err := l.client.Do(req, resp); err != nil {
						failures[client] = err
						return
					}
					results[client] = append(results[client], time.Since(start))
					if resp.StatusCode() != 200 {
						failures[client] = fmt.Errorf("status %d: %s", resp.StatusCode(), resp.Body())
						return
					}
				}
			})
		}
		wg.Wait()
		return slices.Concat(results...), errors.Join(failures...)
	}

	if _, err := run(duration / 5); err != nil { // warm up
		return err
	}
	cpu, start := cpuTime(pid), time.Now()
	times, err := run(duration)
	if err != nil {
		return err
	}
	report(s.name, clients, times, time.Since(start), cpuTime(pid)-cpu, memory(pid, "VmRSS"))
	return nil
}

func report(name string, clients int, times []time.Duration, elapsed, cpu time.Duration, rss int) {
	slices.Sort(times)
	at := func(share float64) int64 { return times[int(share*float64(len(times)-1))].Nanoseconds() }
	total := time.Duration(0)
	for _, t := range times {
		total += t
	}

	fmt.Printf("BenchmarkServer/%s/c=%d %d %d ns/op %d p50-ns %d p95-ns %d p99-ns %.1f req/s %d cpu-ns/op %d rss-bytes\n",
		name, clients, len(times), total.Nanoseconds()/int64(len(times)), at(0.5), at(0.95), at(0.99),
		float64(len(times))/elapsed.Seconds(), cpu.Nanoseconds()/int64(len(times)), rss)
}

// realtime measures the time from an update until all subscribers have its event.
func (l *loader) realtime(subscribers int, duration time.Duration, pid int) error {
	address := strings.Replace(l.url, "http", "ws", 1) + "/api/realtime/content?schema=post&event=update&select=title"
	dialer := fhws.Dialer{Subprotocols: []string{"Authorization", l.admin}}
	received := make(chan error, subscribers)
	for range subscribers {
		conn, resp, err := dialer.Dial(address, nil)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		defer func() { _ = conn.Close() }()
		// The answer tells that the subscription is active.
		if err := conn.WriteMessage(fhws.TextMessage, []byte("ready")); err != nil {
			return err
		}
		if _, _, err := conn.ReadMessage(); err != nil {
			return err
		}
		go func() {
			for {
				_, _, err := conn.ReadMessage()
				received <- err
				if err != nil {
					return
				}
			}
		}()
	}

	var times []time.Duration
	cpu, begin := cpuTime(pid), time.Now()
	for i := 0; time.Since(begin) < duration; i++ {
		start := time.Now()
		if err := l.call(func(req *fasthttp.Request) {
			l.request(req, "PUT", "/api/content/post/"+l.id(), l.admin, map[string]any{"title": fmt.Sprint("event ", i)})
		}, &struct{}{}); err != nil {
			return err
		}
		for range subscribers {
			if err := <-received; err != nil {
				return err
			}
		}
		times = append(times, time.Since(start))
	}
	report("realtime", subscribers, times, time.Since(begin), cpuTime(pid)-cpu, memory(pid, "VmRSS"))
	return nil
}
