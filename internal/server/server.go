package server

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/BlackVS/aicrew/internal/aimemread"
	"github.com/BlackVS/aicrew/internal/forge"
	"github.com/BlackVS/aicrew/internal/forgeident"
	"github.com/BlackVS/aicrew/internal/gatecheck"
	"github.com/BlackVS/aicrew/internal/hubteams"
	"github.com/BlackVS/aicrew/internal/reconcile"
	"github.com/BlackVS/aicrew/internal/store"
	"github.com/BlackVS/aicrew/internal/verifier"
	"github.com/BlackVS/aicrew/internal/version"
)

// Bounds of every request.
const (
	// MaxBodyBytes caps a request body. A declared larger body is refused
	// before any handler runs; reading past the cap fails.
	MaxBodyBytes   = 64 << 10
	MaxHeaderBytes = 16 << 10

	readHeaderTimeout = 5 * time.Second
	readTimeout       = 15 * time.Second
	writeTimeout      = 15 * time.Second
	idleTimeout       = 60 * time.Second
)

// Server is aicrew's HTTPS service.
type Server struct {
	cfg   Config
	store *store.Store
	log   *slog.Logger
	tls   *tls.Config
	// routes maps an exact path, then an exact method, to its route.
	routes map[string]map[string]route
	http   *http.Server
	// verifier redeems aimem proofs at session entry; nil when no aimem
	// hub is configured.
	verifier store.Verifier
	// hubs are the configured hubs by name (bindHubs).
	hubs map[string]hubBinding
	// grantsEvery is how often the grants snapshot is refreshed
	// (GrantsRefresh; tests shorten it).
	grantsEvery time.Duration
	// grantsClock stamps a grants read; nil is the wall clock. Tests step
	// it, since the store keeps only a read no older than the last.
	grantsClock func() time.Time
	// boardEvery is how often the hubs' board feeds are read (BoardTick;
	// tests shorten it), and boardPaused when each hub may be read again
	// after it asked to wait (board.go; the board loop's alone).
	boardEvery time.Duration
	// eventsEvery is how often the event queues are delivered (EventTick;
	// tests shorten it).
	eventsEvery time.Duration
	boardPaused map[string]time.Time
	// reader is aimem's read scope for settling member-driven steps; nil
	// when no read credential is configured, so those steps stay pending.
	reader store.ReservationReader
	// loop is aicrewd's reconciliation loop over the configured read scope
	// (crew-execution b3b); nil without one, and never for a test's reader.
	loop *reconcile.Loop
	// Per-address limits on the unauthenticated routes, and per-session on
	// handle refresh.
	challengeLimit, tokenLimit, refreshLimit *limiter
	redemption                               redemptionState // redemption.go
	admin                                    adminState      // admin.go
	live                                     liveness        // control.go
	forgeIDs                                 *forgeident.Keeper
	// gateForge is the forge client of the hub's own reads (gate.go,
	// accepthead.go), each through forge.HubClient; nil, as aicrewd builds
	// the server, is a new client.
	gateForge *forge.Client
	// mergeEvery is how often the merge job looks (MergeEvery; tests
	// shorten it), and bound, when set, replaces the hub's bound check
	// (mergejob.go; tests stand in for it).
	mergeEvery time.Duration
	// mergeKick wakes the merge job after an accept, so it looks at once
	// rather than at its next tick.
	mergeKick chan struct{}
	// The rights between hub names (directions.go).
	rights      rightsState
	rightsEvery time.Duration
	rightsHold  time.Duration
	rightsWait  time.Duration
	rightsKick  chan struct{}
	rightsClock func() time.Time // tests set it
	bound       func(c *forge.Client, app int64) forge.BoundCheck
	// gateFn, when set, replaces the gate check the merge job runs. Only
	// the job's tests set it, to stand in for the gates' many sources.
	gateFn func(ctx context.Context, c store.Caller, id string) (gatecheck.Answer, store.Attempt, error)
	// boardFn, when set, replaces the hub's peer reads the gate check
	// reads. Only tests set it, to run the real gate check on review records
	// they write.
	boardFn func(teamID string) gatecheck.Board
}

// Option adjusts a Server before it serves.
type Option func(*Server)

// WithVerifier replaces the aimem verifier the configuration would build. It
// exists for tests of the service's clients, which stand in for aimem.
func WithVerifier(v store.Verifier) Option { return func(s *Server) { s.verifier = v } }

// WithGateForge replaces the gate check's forge client. It exists for
// tests, which stand in for a forge.
func WithGateForge(c *forge.Client) Option { return func(s *Server) { s.gateForge = c } }

// WithBoundCheck replaces the hub's bound check on GitHub. It exists for
// tests, which stand in for the forge's form of it.
func WithBoundCheck(b func(c *forge.Client, app int64) forge.BoundCheck) Option {
	return func(s *Server) { s.bound = b }
}

// WithMergeEvery replaces how often the merge job looks. It exists for
// tests.
func WithMergeEvery(d time.Duration) Option { return func(s *Server) { s.mergeEvery = d } }

// WithReader replaces the read scope the configuration would build. It
// exists for tests, which stand in for aimem.
func WithReader(r store.ReservationReader) Option { return func(s *Server) { s.reader = r } }

// New builds the service over an open store. It loads the certificate and
// key now, so a bad pair fails at start rather than at the first handshake.
func New(cfg Config, st *store.Store, log *slog.Logger, opts ...Option) (*Server, error) {
	if st == nil || log == nil {
		return nil, errors.New("server: a store and a logger are required")
	}
	cert, err := tls.LoadX509KeyPair(cfg.TLSCertFile, cfg.TLSKeyFile)
	if err != nil {
		return nil, fmt.Errorf("load tls_cert_file and tls_key_file: %w", err)
	}
	s := &Server{
		cfg: cfg, store: st, log: log, routes: map[string]map[string]route{},
		tls: &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
			NextProtos:   []string{"http/1.1"},
		},
	}
	if err := s.bindHubs(); err != nil {
		return nil, err
	}
	if err := s.checkOperatorToken(); err != nil {
		return nil, fmt.Errorf("operator_token_file: %w", err)
	}
	if err := s.openForgeIdentities(); err != nil {
		return nil, err
	}
	for _, o := range opts {
		o(s)
	}
	st.SetNameDisabler(func(ctx context.Context, alias, teamID, agentID string) (string, error) {
		n, _, err := s.disableName(ctx, alias, teamID, agentID)
		return n.Name, err
	})
	s.challengeLimit = newLimiter(ChallengesPerMinute, time.Minute)
	s.tokenLimit = newLimiter(ExchangesPerMinute, time.Minute)
	s.refreshLimit = newLimiter(RefreshesPerMinute, time.Minute)
	s.handle(http.MethodGet, "/healthz", s.health)
	s.handleOwnBody(http.MethodPost, IntrospectPath, s.introspect)
	s.handleOwnBody(http.MethodPost, CoordinationPath, s.coordination)
	s.handleOwnBody(http.MethodPost, ChallengesPath, s.challenge)
	s.handleOwnBody(http.MethodPost, TokenPath, s.token)
	s.handle(http.MethodGet, SessionPath, s.sessionStatus)
	s.handleOwnBody(http.MethodPost, LeavePath, s.leave)
	s.registerAttempts()
	s.registerInbox()
	s.registerCapabilities()
	s.registerRedemption()
	s.registerAdmin()
	s.registerForgeIdentities()
	s.registerEscalations()
	s.registerControl()
	s.registerForgeEvents()
	s.registerMerges()
	s.registerGate()
	s.registerAttemptHandoff()
	s.registerTurns()
	s.registerPauseObeyed()
	s.registerTeamName()
	s.registerDirections()
	s.http = &http.Server{
		Handler:           s.logged(s.limitBody(http.HandlerFunc(s.dispatch))),
		ReadHeaderTimeout: readHeaderTimeout,
		ReadTimeout:       readTimeout,
		WriteTimeout:      writeTimeout,
		IdleTimeout:       idleTimeout,
		MaxHeaderBytes:    MaxHeaderBytes,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
	return s, nil
}

// ListenAndServe listens on the configured address and serves until ctx
// ends; see Serve.
func (s *Server) ListenAndServe(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.cfg.ListenAddr)
	if err != nil {
		return fmt.Errorf("listen on listen_addr: %w", err)
	}
	return s.Serve(ctx, ln)
}

// Serve accepts TLS connections on ln until ctx ends. It then stops
// accepting, lets requests in flight finish within the shutdown timeout, and
// returns. The caller closes the store afterwards. Every connection is TLS:
// a plain-HTTP request gets the HTTP server's own refusal and never reaches
// a handler.
func (s *Server) Serve(ctx context.Context, ln net.Listener) error {
	s.log.Info("listening", "addr", ln.Addr().String())
	if s.loop != nil {
		loopCtx, stopLoop := context.WithCancel(ctx)
		looped := make(chan struct{})
		go func() { s.loop.Run(loopCtx); close(looped) }()
		defer func() { stopLoop(); <-looped }()
	}
	if s.readsGrants() {
		grantsCtx, stopGrants := context.WithCancel(ctx)
		refreshed := make(chan struct{})
		go func() { s.runGrants(grantsCtx); close(refreshed) }()
		defer func() { stopGrants(); <-refreshed }()
	}
	if s.readsBoard() {
		boardCtx, stopBoard := context.WithCancel(ctx)
		read := make(chan struct{})
		go func() { s.runBoard(boardCtx); close(read) }()
		defer func() { stopBoard(); <-read }()
	}
	if s.mergeEvery > 0 {
		mergeCtx, stopMerges := context.WithCancel(ctx)
		merged := make(chan struct{})
		go func() { s.runMerges(mergeCtx); close(merged) }()
		defer func() { stopMerges(); <-merged }()
	}
	if s.rightsEvery > 0 {
		rightsCtx, stopRights := context.WithCancel(ctx)
		applied := make(chan struct{})
		go func() { s.runRights(rightsCtx); close(applied) }()
		defer func() { stopRights(); <-applied }()
	}
	eventsCtx, stopEvents := context.WithCancel(ctx)
	delivered := make(chan struct{})
	go func() { s.runEvents(eventsCtx); close(delivered) }()
	defer func() { stopEvents(); <-delivered }()
	served := make(chan error, 1)
	go func() { served <- s.http.Serve(tls.NewListener(ln, s.tls)) }()
	select {
	case err := <-served:
		return err
	case <-ctx.Done():
	}
	s.log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.Background(), time.Duration(s.cfg.ShutdownTimeout))
	defer cancel()
	err := s.http.Shutdown(sctx)
	if serr := <-served; err == nil && serr != nil && !errors.Is(serr, http.ErrServerClosed) {
		err = serr
	}
	return err
}

// route is one registered handler. A route that owns its body refuses an
// oversized one by its own contract instead of the generic 413, and must do
// so after its own authentication.
type route struct {
	h        http.HandlerFunc
	ownsBody bool
}

// handle registers h for exactly one method on exactly one path.
func (s *Server) handle(method, path string, h http.HandlerFunc) {
	s.register(method, path, route{h: h})
}

// handleOwnBody registers a route that refuses an oversized body itself.
func (s *Server) handleOwnBody(method, path string, h http.HandlerFunc) {
	s.register(method, path, route{h: h, ownsBody: true})
}

func (s *Server) register(method, path string, rt route) {
	if s.routes[path] == nil {
		s.routes[path] = map[string]route{}
	}
	s.routes[path][method] = rt
}

// noSessionToken are the routes under /v1/crew/ whose Authorization header is
// no session token: they carry a proof, an invitation code or a hub's peer
// credential, and TokenPath the session token in its form. Every other route
// there takes one, a new one included.
var noSessionToken = map[string]bool{ChallengesPath: true, TokenPath: true, IntrospectPath: true, CoordinationPath: true,
	InvitationBeginPath: true, InvitationCompletePath: true}

// dispatch matches the request path and method exactly. The only pattern is
// an attempt's ID in the step routes, which must have the ID's shape. There
// is no path cleaning, no decoding and no redirect: any other path is 404,
// and any other method on a known path, HEAD included, is 405. Before any
// handler of a member route runs, the session token of the Authorization
// header confirms its session (confirmed, session.go).
func (s *Server) dispatch(w http.ResponseWriter, r *http.Request) {
	methods, ok := s.routes[s.routeKey(r)]
	if !ok {
		writeJSON(w, http.StatusNotFound, map[string]string{"code": "not_found"})
		return
	}
	rt, ok := methods[r.Method]
	if !ok {
		allowed := make([]string, 0, len(methods))
		for m := range methods {
			allowed = append(allowed, m)
		}
		sort.Strings(allowed)
		w.Header().Set("Allow", strings.Join(allowed, ", "))
		s.refuseShared(w, r, http.StatusMethodNotAllowed, "method_not_allowed")
		return
	}
	if key := s.routeKey(r); strings.HasPrefix(key, "/v1/crew/") && !noSessionToken[key] && !s.confirmed(w, r, sessionToken(r), false) {
		return
	}
	rt.h(w, r)
}

// refuseShared answers a refusal made before any handler runs. The client
// session routes get their envelope, with RFC 6749's members on the token
// endpoint; every other path keeps the bare code.
func (s *Server) refuseShared(w http.ResponseWriter, r *http.Request, status int, code string) {
	switch key := s.routeKey(r); {
	case key == ChallengesPath, key == TokenPath, key == SessionPath, key == LeavePath,
		key == AttemptsPath, key == EndStepPath, strings.HasPrefix(key, AttemptsPath+"/"):
		s.refuseSession(w, r, code, key == TokenPath, 0)
	case key == InvitationBeginPath, key == InvitationCompletePath:
		s.refuseRedemption(w, r, code, 0) // redemption.go: counted, with the envelope
	default:
		writeJSON(w, status, map[string]string{"code": code})
	}
}

// routeKey is the registered path a request's path matches: the path itself,
// or an attempt step's route template. It is "" when nothing matches.
func (s *Server) routeKey(r *http.Request) string {
	path := requestPath(r)
	if _, ok := s.routes[path]; ok {
		return path
	}
	if _, route, ok := attemptPath(path); ok {
		return route
	}
	return ""
}

// routeOf names the route a request matches, for the log: the method and
// the registered path, or "unmatched". It never returns request text that
// no route registered.
func (s *Server) routeOf(r *http.Request) string {
	key := s.routeKey(r)
	if _, ok := s.routes[key][r.Method]; ok {
		return r.Method + " " + key
	}
	return "unmatched"
}

// requestPath is the path exactly as the client sent it in the request
// target, before the query. URL.Path is not used: it is percent-decoded, so
// "/%68ealthz" would read as "/healthz".
func requestPath(r *http.Request) string {
	path, _, _ := strings.Cut(r.RequestURI, "?")
	return path
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": version.Get().Version})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// limitBody refuses a declared body over MaxBodyBytes before any handler
// runs, unless the matched route owns its body, and caps what any handler can
// read of a body.
func (s *Server) limitBody(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.ContentLength > MaxBodyBytes && !s.routes[s.routeKey(r)][r.Method].ownsBody {
			// Closing the connection keeps the HTTP server from reading
			// the refused body to reuse the connection.
			w.Header().Set("Connection", "close")
			s.refuseShared(w, r, http.StatusRequestEntityTooLarge, "request_too_large")
			return
		}
		r.Body = http.MaxBytesReader(w, r.Body, MaxBodyBytes)
		next.ServeHTTP(w, r)
	})
}

// requestNow is the clock read once at a request's entry (logged). A test
// replaces it.
var requestNow = time.Now

type entryKey struct{}

// requestEntry is the time the request entered the service, before its
// authentication and its body were read: the server's write deadline runs
// from the end of the request's headers, so a budget of hub reads starts
// here. A request that did not pass logged has none: the zero time, whose
// budget is spent, so its hub reads answer unknown.
func requestEntry(r *http.Request) time.Time {
	t, _ := r.Context().Value(entryKey{}).(time.Time)
	return t
}

// logged records each request's method, matched route, status and duration.
// It never records headers, bodies, the query string or the raw path, so a
// secret sent in any of them cannot reach the log. It also records the
// request's entry (requestEntry), before any other handler runs.
func (s *Server) logged(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		r = r.WithContext(context.WithValue(r.Context(), entryKey{}, requestNow()))
		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(rec, r)
		s.log.Info("request", "method", r.Method, "route", s.routeOf(r), "status", rec.status,
			"duration_ms", time.Since(start).Milliseconds())
	})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	wrote  bool
}

func (r *statusRecorder) WriteHeader(code int) {
	if !r.wrote {
		r.status, r.wrote = code, true
	}
	r.ResponseWriter.WriteHeader(code)
}

func (r *statusRecorder) Write(b []byte) (int, error) {
	r.wrote = true
	return r.ResponseWriter.Write(b)
}

// hubBinding is one configured hub as the service uses it: its stable ID
// and, when the hub issued them, its team.register and team.read client.
type hubBinding struct {
	id    string
	teams hubTeams
}

// hubTeams is what the service asks of a hub's team operations;
// *hubteams.Client is the real one.
type hubTeams interface {
	CanRegister() bool
	CanRead() bool
	Register(ctx context.Context, teamID, name string) (hubteams.Registration, error)
	ReadTeam(ctx context.Context, teamID string) (hubteams.Team, error)
	ReadTeams(ctx context.Context) ([]hubteams.Team, error)
	CanEnsureNames() bool
	EnsureTeamName(ctx context.Context, teamID, agentID string, req hubteams.TeamNameRequest) (hubteams.TeamName, error)
	GiveTeamNameRight(ctx context.Context, teamID, agentID, sender string) (hubteams.TeamNameRight, error)
	DisableTeamName(ctx context.Context, teamID, agentID string) (hubteams.TeamName, error)
	WithdrawTeamNameRight(ctx context.Context, teamID, agentID, sender string) error
}

// WithHub binds a hub alias to a hub ID and its team operations, replacing
// what the configuration would build. Tests use it.
func WithHub(name, hubID string, teams hubTeams) Option {
	return func(s *Server) { s.hubs[name] = hubBinding{id: hubID, teams: teams} }
}

// bindHubs builds the configured hubs' clients: a redemption verifier per
// hub, routed by the challenge's hub ID; the reservation read scope and the
// reconciliation loop from the one hub that has a read credential; and each
// hub's team client.
func (s *Server) bindHubs() error {
	cfg := s.cfg
	hubs := cfg.Hubs()
	s.hubs = map[string]hubBinding{}
	s.grantsEvery = GrantsRefresh
	s.boardEvery = BoardTick
	s.mergeEvery = MergeEvery
	s.mergeKick = make(chan struct{}, 1)
	s.rightsEvery, s.rightsHold, s.rightsWait = RightsEvery, rightsHold, rightsWait
	s.rightsKick = make(chan struct{}, 1)
	s.eventsEvery = EventTick
	if len(hubs) == 0 {
		return nil
	}
	if cfg.Aimem != nil {
		s.log.Warn("aicrewd.json: the aimem block is read as aimem_hubs[" + LegacyHubName + "]; it is kept " +
			"until every member runs a release past it, then removed in a later minor release the CHANGELOG " +
			"announces; move it into aimem_hubs with its name and hub_id")
	}
	verifiers := hubVerifier{}
	readScope := cfg.ReadScope()
	for i, h := range hubs {
		at := fmt.Sprintf("aimem_hubs[%d]", i)
		if cfg.Aimem != nil {
			at = "aimem"
		}
		key := "redemption_token_file"
		if h.PeerTokenFile != "" {
			key = "peer_token_file"
		}
		v, err := verifier.New(verifierConfig(h, cfg.ServiceID))
		if err != nil {
			return fmt.Errorf("%s: %w", at, err)
		}
		if err := v.CheckCredential(); err != nil {
			return fmt.Errorf("%s.%s: %w", at, key, err)
		}
		verifiers[h.HubID] = v
		if h.Name == readScope {
			// The first hub whose binding can read serves the read scope
			// (svcconfig validates that no later one names a read file).
			if h.PeerTokenFile == "" {
				key = "read_token_file"
			}
			r, err := aimemread.New(readerConfig(h, cfg.ServiceID))
			if err != nil {
				return fmt.Errorf("%s: %w", at, err)
			}
			if err := r.CheckCredential(); err != nil {
				return fmt.Errorf("%s.%s: %w", at, key, err)
			}
			var scope store.ReservationReader = r
			if h.HubID != "" {
				scope = store.HubReader{ReservationReader: r, HubID: h.HubID}
			}
			s.reader = scope
			s.loop = reconcile.New(s.store, scope, s.log)
		}
		b := hubBinding{id: h.HubID}
		if tc, ok := h.TeamsConfig(cfg.ServiceID); ok {
			c, err := hubteams.New(tc)
			if err != nil {
				return fmt.Errorf("%s: %w", at, err)
			}
			if err := c.CheckCredentials(); err != nil {
				if h.PeerTokenFile != "" {
					return fmt.Errorf("%s.peer_token_file: %w", at, err)
				}
				return fmt.Errorf("%s: team credentials: %w", at, err)
			}
			b.teams = c
		}
		if h.PeerTokenFile == "" && cfg.Aimem == nil {
			s.log.Warn(at + ": no task.read credential: the gate check's G10 reads the task's size as unknown; move " +
				"the binding to one peer credential (aimem-peer.token, then aicrew hub add with its directory)")
		}
		if h.PeerTokenFile == "" && h.BoardReadTokenFile == "" && cfg.Aimem == nil {
			s.log.Warn(at + ": no board_read_token_file: this hub's board changes wake no coordinator; run aimem " +
				"identity peer provision again on the hub (aimem 0.10.0 or later), then aicrew hub add with its directory")
		}
		s.hubs[h.Name] = b
	}
	if cfg.Aimem != nil {
		// The legacy block names no hub ID: its one verifier redeems every
		// challenge, as before named hubs.
		s.verifier = verifiers[""]
	} else {
		s.verifier = verifiers
	}
	return nil
}

// hubVerifier routes a redemption to its hub's verifier by the challenge's
// hub ID.
type hubVerifier map[string]store.Verifier

func (m hubVerifier) Redeem(ctx context.Context, req store.RedeemRequest) (store.VerifiedIdentity, error) {
	v, ok := m[req.HubID]
	if !ok {
		return store.VerifiedIdentity{}, &verifier.Error{Code: "peer_unknown", Reason: "hub"}
	}
	return v.Redeem(ctx, req)
}
