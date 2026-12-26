// Package forge is aicrew-agent's view of a forge (GitHub, Gitea or GitLab)
// with a member's own token (docs/proposals/PILOT-1-FOLLOWUPS.md, section
// 3): who the token authenticates as, a repository's default branch and a
// branch's head commit. Its only writes are on pull requests (pulls.go):
// opening one, labelling it and commenting on it. It never logs or returns a
// token, and never follows a redirect to another host, so a token sent to
// one host never reaches another.
package forge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

// Kind is a forge's API dialect.
type Kind string

// The dialects.
const (
	GitHub Kind = "github"
	Gitea  Kind = "gitea"
	GitLab Kind = "gitlab"
)

// Valid reports whether k is a known dialect.
func (k Kind) Valid() bool { return k == GitHub || k == Gitea || k == GitLab }

// Errors a caller tells apart.
var (
	// ErrUnreachable is a forge that could not be reached or answered with
	// a server error: nothing is known about the token.
	ErrUnreachable = errors.New("the forge could not be reached")
	// ErrRejected is a token the forge refused (401 or 403).
	ErrRejected = errors.New("the forge rejected the token")
	// ErrNotFound is a repository, branch, pull request or label the forge
	// does not show to the token.
	ErrNotFound = errors.New("the forge shows no such repository, branch, pull request or label to this token")
	// ErrForbidden is a write the forge refuses a valid token (403): the
	// account lacks the access it needs.
	ErrForbidden = errors.New("the forge forbids this to the token's account")
)

// maxBody bounds a forge answer.
const maxBody = 1 << 20

// hostShape is a host as a clone URL names it, lowercased: a DNS name or an
// IPv4 address, with an optional port.
var hostShape = regexp.MustCompile(`^[a-z0-9]([a-z0-9.-]{0,251}[a-z0-9])?(:[0-9]{1,5})?$`)

// NormalizeHost lowercases a host[:port], drops https's default port and
// checks its shape, so github.com and github.com:443 are one host.
func NormalizeHost(host string) (string, error) {
	h := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ":443")
	if !hostShape.MatchString(h) {
		return "", fmt.Errorf("%q is not a forge host: a host name with an optional port", host)
	}
	return h, nil
}

// Repository splits a clone URL into its forge host and repository path
// (owner/name, without .git). It reads https://host[:port]/path,
// ssh://[user@]host[:port]/path and the scp form user@host:path. Its errors
// never quote the input, which may carry a credential.
func Repository(cloneURL string) (host, path string, err error) {
	raw := strings.TrimSpace(cloneURL)
	switch {
	case strings.HasPrefix(raw, "https://"), strings.HasPrefix(raw, "ssh://"):
		u, perr := url.Parse(raw)
		if perr != nil || u.Host == "" || u.RawQuery != "" || u.Fragment != "" {
			return "", "", errors.New("the repository is not a clone URL: a host, a path, no query or fragment")
		}
		if u.Scheme == "https" && u.User != nil {
			// A credential in the URL would land in the clone's configuration.
			return "", "", errors.New("an https clone URL must not carry a user or a credential")
		}
		host, path = u.Host, u.Path
		if u.Scheme == "ssh" {
			// An ssh port is not the forge's https port: the API is on the host.
			host = u.Hostname()
		}
	case strings.Contains(raw, "@") && strings.Contains(raw, ":") && !strings.Contains(raw, "://"):
		at := strings.Index(raw, "@")
		colon := strings.Index(raw[at:], ":") + at
		host, path = raw[at+1:colon], raw[colon+1:]
	default:
		return "", "", errors.New("the repository is not a clone URL: https://, ssh:// or user@host:path")
	}
	if host, err = NormalizeHost(host); err != nil {
		return "", "", errors.New("the repository's host is not a forge host: a host name with an optional port")
	}
	path = strings.TrimSuffix(strings.Trim(path, "/"), ".git")
	parts := strings.Split(path, "/")
	if len(parts) < 2 {
		return "", "", errors.New("the repository names no owner/repository")
	}
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return "", "", errors.New("the repository names no owner/repository")
		}
	}
	return host, path, nil
}

// Service is the host as WORKSPACE's credential reference spells it: each
// part of `<service>.<account>.<purpose>` is lowercase letters, digits and
// '-', so '.' and ':' become '-' (github.com is github-com, and
// gitea.example.org:3000 is gitea-example-org-3000).
func Service(host string) string { return EncodePart(host) }

// EncodePart lowercases s and replaces every character outside
// [a-z0-9-] by '-'. The encoding is one-way: a reference is found through
// the home's records, never parsed back.
func EncodePart(s string) string {
	b := []byte(strings.ToLower(s))
	for i, c := range b {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-') {
			b[i] = '-'
		}
	}
	return string(b)
}

// Client reads forges over https with one http.Client.
type Client struct {
	HTTP *http.Client
	// Strict is the hub's reading of a forge (aicrew task 01a27382-0d6b, the
	// gate check): no redirect is followed, so the answer with the redirect
	// status is the answer and no reader takes it; and a JSON answer is
	// taken only whole and unambiguous (strictAnswer). A member's client
	// leaves it false.
	Strict bool
}

// requestLimit bounds one request, its answer's body included.
const requestLimit = 20 * time.Second

// NewClient is a client with the system roots, a bounded timeout and no
// redirect to another host.
func NewClient() *Client {
	return &Client{HTTP: &http.Client{Timeout: requestLimit}}
}

// HubClient is the client every read of the hub's own makes (the gate
// check and the accept's head): a copy of c, or a new client when c is nil,
// with Strict set. The copy leaves c as it was.
func HubClient(c *Client) *Client {
	cl := Client{}
	if c != nil {
		cl = *c
	}
	cl.Strict = true
	return &cl
}

func (c *Client) http() *http.Client {
	base := c.HTTP
	if base == nil {
		base = &http.Client{Timeout: requestLimit}
	}
	cl := *base
	if c.Strict {
		cl.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
		return &cl
	}
	cl.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 {
			return errors.New("too many redirects")
		}
		if !strings.EqualFold(req.URL.Host, via[0].URL.Host) || req.URL.Scheme != "https" {
			return fmt.Errorf("refused a redirect to %s: a token never leaves its host", req.URL.Host)
		}
		return nil
	}
	return &cl
}

// apiBase is the dialect's API root on host.
func apiBase(host string, k Kind) string {
	switch k {
	case GitHub:
		if host == "github.com" {
			return "https://api.github.com"
		}
		return "https://" + host + "/api/v3"
	case Gitea:
		return "https://" + host + "/api/v1"
	default:
		return "https://" + host + "/api/v4"
	}
}

// Detect names host's dialect. github.com and gitlab.com are known; any
// other host is told apart by public endpoints that need no token: Gitea's
// /api/v1/version, then GitHub Enterprise's /api/v3/meta; otherwise GitLab,
// which WhoAmI then verifies.
func (c *Client) Detect(ctx context.Context, host string) (Kind, error) {
	switch host {
	case "github.com":
		return GitHub, nil
	case "gitlab.com":
		return GitLab, nil
	}
	var v struct {
		Version string `json:"version"`
	}
	ok, err := c.probe(ctx, "https://"+host+"/api/v1/version", &v)
	if err != nil {
		return "", err
	}
	if ok && v.Version != "" {
		return Gitea, nil
	}
	var meta map[string]any
	if ok, err = c.probe(ctx, "https://"+host+"/api/v3/meta", &meta); err != nil {
		return "", err
	}
	if ok && meta != nil {
		return GitHub, nil
	}
	return GitLab, nil
}

// probe GETs a public URL without a token: true with out decoded on a JSON
// 200, false on any other answer, an error only when the host is not
// reachable.
func (c *Client) probe(ctx context.Context, u string, out any) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := c.http().Do(req)
	if err != nil {
		return false, fmt.Errorf("%w: %s", ErrUnreachable, reason(err))
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, nil
	}
	return json.NewDecoder(io.LimitReader(resp.Body, maxBody)).Decode(out) == nil, nil
}

// Identity is who a token authenticates as.
type Identity struct {
	Account     string // the login the forge reports
	Name        string // the display name, for commits
	CommitEmail string // the address commits are authored with
}

// WhoAmI asks host who token authenticates as.
func (c *Client) WhoAmI(ctx context.Context, host string, k Kind, token string) (Identity, error) {
	var u struct {
		ID          int64  `json:"id"`
		Login       string `json:"login"`
		Username    string `json:"username"`
		Name        string `json:"name"`
		FullName    string `json:"full_name"`
		Email       string `json:"email"`
		CommitEmail string `json:"commit_email"`
		PublicEmail string `json:"public_email"`
	}
	if err := c.get(ctx, host, k, token, "/user", &u); err != nil {
		return Identity{}, err
	}
	id := Identity{Account: u.Login, Name: u.Name}
	switch k {
	case GitHub:
		// GitHub's no-reply address keeps a member's own address private.
		mail := "github.com"
		if host != "github.com" {
			mail = host
		}
		id.CommitEmail = fmt.Sprintf("%d+%s@users.noreply.%s", u.ID, u.Login, hostname(mail))
	case Gitea:
		id.Name = first(u.FullName, u.Login)
		id.CommitEmail = first(u.Email, u.Login+"@noreply."+hostname(host))
	case GitLab:
		id.Account = u.Username
		id.CommitEmail = first(u.CommitEmail, u.PublicEmail, u.Username+"@noreply."+hostname(host))
	}
	if id.Name == "" {
		id.Name = id.Account
	}
	if id.Account == "" {
		return Identity{}, errors.New("the forge's answer names no account")
	}
	return id, nil
}

// DefaultBranch is the repository's default branch.
//
// The branch is taken only from the exact key default_branch holding a
// non-empty string: a struct decoder would match the key in any spelling of
// its case, so the answer is read as generic JSON instead.
func (c *Client) DefaultBranch(ctx context.Context, host string, k Kind, token, path string) (string, error) {
	v, err := c.readJSON(ctx, host, k, token, repoPath(k, path))
	if err != nil {
		return "", err
	}
	m, _ := v.(map[string]any)
	b, ok := m["default_branch"].(string)
	if !ok || b == "" {
		return "", ErrNoDefaultBranch
	}
	return b, nil
}

// ErrNoDefaultBranch is a repository answer without the exact key
// default_branch holding a non-empty string.
var ErrNoDefaultBranch = errors.New("the forge's answer names no default branch")

var commitShape = regexp.MustCompile(`^[0-9a-f]{40}$`)

// BranchHead is the commit a branch points at.
func (c *Client) BranchHead(ctx context.Context, host string, k Kind, token, path, branch string) (string, error) {
	var b struct {
		Commit struct {
			SHA string `json:"sha"`
			ID  string `json:"id"`
		} `json:"commit"`
	}
	p := repoPath(k, path) + "/branches/" + url.PathEscape(branch)
	if k == GitLab {
		p = repoPath(k, path) + "/repository/branches/" + url.PathEscape(branch)
	}
	if err := c.get(ctx, host, k, token, p, &b); err != nil {
		return "", err
	}
	sha := first(b.Commit.SHA, b.Commit.ID)
	if !commitShape.MatchString(sha) {
		return "", errors.New("the forge's answer names no commit")
	}
	return sha, nil
}

// Repository access levels, as RepositoryAccess answers them.
const (
	AccessWrite = "write"
	AccessRead  = "read"
	AccessNone  = ""
)

// RepositoryAccess is what token may do on the repository at path, as the
// forge itself reports it: "write" (push, and so open pull requests), "read",
// or "" when the repository is visible but grants neither. A repository the
// token cannot see is ErrNotFound.
func (c *Client) RepositoryAccess(ctx context.Context, host string, k Kind, token, path string) (string, error) {
	var r struct {
		Permissions struct {
			Push bool `json:"push"`
			Pull bool `json:"pull"`
			// GitLab's levels: 10 guest, 20 reporter, 30 developer and up.
			Project *struct {
				Level int `json:"access_level"`
			} `json:"project_access"`
			Group *struct {
				Level int `json:"access_level"`
			} `json:"group_access"`
		} `json:"permissions"`
	}
	if err := c.get(ctx, host, k, token, repoPath(k, path), &r); err != nil {
		return AccessNone, err
	}
	p := r.Permissions
	if k == GitLab {
		level := 0
		for _, a := range []*struct {
			Level int `json:"access_level"`
		}{p.Project, p.Group} {
			if a != nil && a.Level > level {
				level = a.Level
			}
		}
		switch {
		case level >= 30:
			return AccessWrite, nil
		case level >= 20:
			return AccessRead, nil
		}
		return AccessNone, nil
	}
	switch {
	case p.Push:
		return AccessWrite, nil
	case p.Pull:
		return AccessRead, nil
	}
	return AccessNone, nil
}

func repoPath(k Kind, path string) string {
	if k == GitLab {
		return "/projects/" + url.PathEscape(path)
	}
	return "/repos/" + path
}

// get is one authenticated read.
func (c *Client) get(ctx context.Context, host string, k Kind, token, path string, out any) error {
	return c.do(ctx, http.MethodGet, host, k, token, path, nil, out)
}

// do is one authenticated request: in, when not nil, is sent as JSON, and a
// JSON answer is decoded into out when out is not nil. A write the forge
// refuses with 403 is ErrForbidden, not ErrRejected: the token is valid but
// may not do this. Any other refusal carries the forge's own message.
func (c *Client) do(ctx context.Context, method, host string, k Kind, token, path string, in, out any) error {
	return c.doURL(ctx, method, apiBase(host, k)+path, k, token, in, out)
}

// doURL is do at the full URL u, for an endpoint outside the dialect's API
// root (GitHub's GraphQL).
func (c *Client) doURL(ctx context.Context, method, u string, k Kind, token string, in, out any) error {
	_, err := c.doURLHeader(ctx, method, u, k, token, in, out)
	return err
}

// doURLHeader is doURL that also returns the answer's headers, when the
// forge answered.
func (c *Client) doURLHeader(ctx context.Context, method, u string, k Kind, token string, in, out any) (http.Header, error) {
	var body io.Reader
	if in != nil {
		raw, err := json.Marshal(in)
		if err != nil {
			return nil, err
		}
		body = bytes.NewReader(raw)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch k {
	case GitHub:
		req.Header.Set("Authorization", "Bearer "+token)
	case Gitea:
		req.Header.Set("Authorization", "token "+token)
	case GitLab:
		req.Header.Set("PRIVATE-TOKEN", token)
	default:
		return nil, fmt.Errorf("unknown forge dialect %q", k)
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %s", ErrUnreachable, reason(err))
	}
	defer resp.Body.Close()
	h := resp.Header
	switch {
	case resp.StatusCode == http.StatusForbidden && resp.Header.Get("X-RateLimit-Remaining") == "0":
		// A rate limit is not a verdict on the token: try again later.
		return h, fmt.Errorf("%w: rate limited", ErrUnreachable)
	case resp.StatusCode == http.StatusForbidden:
		// A write the token may not make is ErrForbidden; a read it may
		// not make, ErrRejected. Either names the scope Gitea names.
		msg := refusal(resp.Body)
		base := ErrRejected
		if method != http.MethodGet {
			base = ErrForbidden
		}
		if scopes := missingScopes(k, msg); scopes != nil {
			return h, &ScopeError{Scopes: scopes, base: base}
		}
		if base == ErrForbidden {
			return h, fmt.Errorf("%w%s", ErrForbidden, msg)
		}
		return h, ErrRejected
	case resp.StatusCode == http.StatusUnauthorized:
		return h, ErrRejected
	case resp.StatusCode == http.StatusNotFound:
		return h, ErrNotFound
	case resp.StatusCode >= 500:
		return h, fmt.Errorf("%w: status %d", ErrUnreachable, resp.StatusCode)
	case c.Strict && out != nil && resp.StatusCode != http.StatusOK &&
		(resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusCreated):
		// A strict read that expects a value takes it only from a 200: "no
		// content" holds no value, and "created" does not answer a read.
		return h, fmt.Errorf("%w: status %d holds no value to read", ErrNotJSON, resp.StatusCode)
	case resp.StatusCode == http.StatusNoContent:
		return h, nil
	case resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusCreated:
		return h, &StatusError{Code: resp.StatusCode, Message: refusal(resp.Body)}
	}
	if out == nil {
		return h, nil
	}
	if c.Strict {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody+1))
		if err != nil {
			return h, fmt.Errorf("%w: %s", ErrUnreachable, reason(err))
		}
		if len(raw) > maxBody {
			return h, fmt.Errorf("%w: it is longer than %d bytes", ErrNotJSON, maxBody)
		}
		if err := strictAnswer(raw); err != nil {
			return h, fmt.Errorf("%w: %v", ErrNotJSON, err)
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return h, fmt.Errorf("%w: %v", ErrNotJSON, err)
		}
		return h, nil
	}
	lim := &io.LimitedReader{R: resp.Body, N: maxBody + 1}
	read := &failedRead{r: lim}
	dec := json.NewDecoder(read)
	err = dec.Decode(out)
	switch {
	case err == nil && dec.InputOffset() <= maxBody:
		// What follows the value is not read as a part of the answer.
		return h, nil
	case lim.N == 0:
		return h, fmt.Errorf("%w: it is longer than %d bytes", ErrNotJSON, maxBody)
	case read.err != nil:
		// The answer did not arrive whole: the limit ended or the connection
		// broke while its body was read, as for a strict client.
		return h, fmt.Errorf("%w: %s", ErrUnreachable, reason(read.err))
	}
	return h, fmt.Errorf("%w: %v", ErrNotJSON, err)
}

// failedRead keeps the error, other than its end, that reading r met: a
// decoder's own error does not say whether the text or the read was bad.
type failedRead struct {
	r   io.Reader
	err error
}

func (f *failedRead) Read(b []byte) (int, error) {
	n, err := f.r.Read(b)
	if err != nil && err != io.EOF {
		f.err = err
	}
	return n, err
}

// MaxAnswer is the bound of a forge's JSON answer, in bytes.
const MaxAnswer = maxBody

// ErrNotJSON is a success answer whose body is not the JSON value a
// reader takes: not JSON, or, for a strict client, not one whole and
// unambiguous value.
var ErrNotJSON = errors.New("the forge's answer is not JSON")

// strictAnswer accepts raw only as exactly one JSON value, with nothing
// but white space after it, in which no object has two keys that are
// equal without regard to case (the same key twice included). Behind it a
// decoder that matches keys loosely, as encoding/json does into a struct,
// and a reader of exact keys read the same value.
func strictAnswer(raw []byte) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	type frame struct {
		object bool
		keys   map[string]bool
		key    bool // the next token of the object is a key
	}
	var stack []*frame
	values := 0
	done := func() { // a value ended
		if len(stack) == 0 {
			values++
		} else if top := stack[len(stack)-1]; top.object {
			top.key = true
		}
	}
	for {
		t, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if len(stack) > 0 {
			if top := stack[len(stack)-1]; top.object && top.key {
				if d, ok := t.(json.Delim); ok && d == '}' {
					stack = stack[:len(stack)-1]
					done()
					continue
				}
				name, _ := t.(string)
				folded := foldKey(name)
				if top.keys[folded] {
					// The key is the forge's text and unbounded: it is not named.
					return errors.New("an object has a key twice, without regard to case")
				}
				top.keys[folded] = true
				top.key = false
				continue
			}
		}
		switch d, _ := t.(json.Delim); d {
		case '{':
			stack = append(stack, &frame{object: true, keys: map[string]bool{}, key: true})
		case '[':
			stack = append(stack, &frame{})
		case ']':
			stack = stack[:len(stack)-1]
			done()
		default:
			done()
		}
	}
	if values != 1 || len(stack) != 0 {
		return errors.New("it holds not exactly one whole value")
	}
	return nil
}

// foldKey is a key folded as strings.EqualFold compares: every rune as the
// smallest of its simple case folding orbit.
func foldKey(s string) string {
	var b strings.Builder
	for _, r := range s {
		m := r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if f < m {
				m = f
			}
		}
		b.WriteRune(m)
	}
	return b.String()
}

// StatusError is an answer with a status no other error names (not 401,
// 403, 404 or a server error): Message is the forge's own, as refusal
// gives it.
type StatusError struct {
	Code    int
	Message string
}

func (e *StatusError) Error() string {
	return fmt.Sprintf("the forge answered status %d%s", e.Code, e.Message)
}

// maxRefusal bounds the forge's message a refusal quotes.
const maxRefusal = 300

// refusal is the forge's own message in a refused answer, as ": message",
// or "" when the answer carries none: GitHub's and Gitea's `message` with
// GitHub's validation `errors`, GitLab's `message` or `error`. It is one
// printable line of at most maxRefusal bytes.
func refusal(body io.Reader) string {
	var r struct {
		Message any `json:"message"`
		Error   any `json:"error"`
		Errors  []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if json.NewDecoder(io.LimitReader(body, 64<<10)).Decode(&r) != nil {
		return ""
	}
	var parts []string
	for _, v := range []any{r.Message, r.Error} {
		switch m := v.(type) {
		case string:
			parts = append(parts, m)
		case []any:
			for _, s := range m {
				parts = append(parts, fmt.Sprint(s))
			}
		case map[string]any:
			// GitLab's validation answer: {"message": {"field": ["problem"]}}.
			keys := make([]string, 0, len(m))
			for key := range m {
				keys = append(keys, key)
			}
			sort.Strings(keys)
			for _, key := range keys {
				parts = append(parts, fmt.Sprintf("%s %v", key, m[key]))
			}
		}
	}
	for _, e := range r.Errors {
		parts = append(parts, e.Message)
	}
	if msg := oneLine(strings.Join(parts, "; ")); msg != "" {
		return ": " + msg
	}
	return ""
}

// oneLine is a forge's message as one printable line of at most maxRefusal
// bytes.
func oneLine(s string) string {
	msg := strings.Map(func(c rune) rune {
		if c < 0x20 || c == 0x7f {
			return ' '
		}
		return c
	}, s)
	msg = strings.TrimSpace(msg)
	if len(msg) > maxRefusal {
		msg = strings.ToValidUTF8(msg[:maxRefusal], "") + "…"
	}
	return msg
}

// reason is a transport error without its URL, which is harmless but long.
func reason(err error) string {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err.Error()
	}
	return err.Error()
}

func hostname(host string) string {
	if h, _, err := net.SplitHostPort(host); err == nil {
		return h
	}
	return host
}

func first(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
