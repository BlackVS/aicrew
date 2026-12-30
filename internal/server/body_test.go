package server

import (
	"encoding/json"
	"errors"
	"fmt"
	"go/ast"
	"go/types"
	"net/http"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/BlackVS/aicrew/internal/opapi"
)

// The rule for a repeated field and for a field in another spelling, state by
// state, at the first level, in a nested object and in a list's entry. odd
// says the body is errKeys, refused that another refusal comes first.
func TestDecodeStrictKeys(t *testing.T) {
	type entry struct {
		Host string `json:"host"`
	}
	type body struct {
		ID   string  `json:"id"`
		Task entry   `json:"task"`
		List []entry `json:"list"`
	}
	id := func(s string) body { return body{ID: s} }
	const odd, refused = "odd", "refused"
	deep := func(n int) string { return strings.Repeat(`{"task":`, n) + `{}` + strings.Repeat(`}`, n) }
	for name, c := range map[string]struct {
		in   string
		want any
	}{
		"once":                                   {`{"id":"a"}`, id("a")},
		"once, null":                             {`{"id":null}`, id("")},
		"once, empty":                            {`{"id":""}`, id("")},
		"twice, a value last":                    {`{"id":"a","id":"b"}`, odd},
		"twice, null last":                       {`{"id":"a","id":null}`, odd},
		"twice, empty last":                      {`{"id":"a","id":""}`, odd},
		"twice, null first":                      {`{"id":null,"id":"a"}`, odd},
		"twice, equal values":                    {`{"id":"a","id":"a"}`, odd},
		"twice, both null":                       {`{"id":null,"id":null}`, odd},
		"another case":                           {`{"ID":"a"}`, odd},
		"another case, null":                     {`{"ID":null}`, odd},
		"exact, then another case":               {`{"id":"a","ID":"b"}`, odd},
		"exact, then another case null":          {`{"id":"a","ID":null}`, odd},
		"another case null, exact, exact null":   {`{"ID":null,"id":"a","id":null}`, odd},
		"two other cases":                        {`{"ID":"a","Id":"b"}`, odd},
		"the Kelvin sign for k":                  {"{\"tas\u212a\":{}}", odd},
		"the long s for s":                       {"{\"ta\u017fk\":{}}", odd},
		"an escaped key":                         {`{"\u0069d":"a"}`, id("a")},
		"an escaped key beside the plain one":    {`{"\u0069d":"a","id":"b"}`, odd},
		"an escaped key in another case":         {`{"\u0049d":"a"}`, odd},
		"an empty key":                           {`{"id":"a","":1}`, refused},
		"a space at the key's end":               {`{"id":"a","id ":"b"}`, refused},
		"an unknown field":                       {`{"id":"a","x":1}`, refused},
		"an unknown field twice":                 {`{"x":1,"x":2}`, refused},
		"an unknown field and a repeated one":    {`{"id":"a","id":"b","x":1}`, refused},
		"an unknown field before a repeated":     {`{"x":1,"id":"a","id":"b"}`, refused},
		"another type and a repeated field":      {`{"id":1,"id":"b"}`, refused},
		"nested, twice":                          {`{"id":"a","task":{"host":"x","host":null}}`, odd},
		"nested, another case":                   {`{"id":"a","task":{"Host":"x"}}`, odd},
		"an object twice":                        {`{"task":{"host":"x"},"task":{}}`, odd},
		"one entry twice":                        {`{"list":[{"host":"x"},{"host":"y","host":"z"}]}`, odd},
		"one entry, another case":                {`{"list":[{"host":"x"},{"HOST":"y"}]}`, odd},
		"the same key in two entries":            {`{"list":[{"host":"x"},{"host":"y"}]}`, body{List: []entry{{"x"}, {"y"}}}},
		"the same key at two levels":             {`{"task":{"host":"x"},"list":[{"host":"x"}]}`, body{Task: entry{"x"}, List: []entry{{"x"}}}},
		"nothing in the object":                  {`{}`, id("")},
		"white space around":                     {" {\n\"id\" : \"a\" } \n", id("a")},
		"a null body":                            {`null`, id("")},
		"an empty body":                          {``, refused},
		"white space only":                       {" \n", refused},
		"a list":                                 {`[]`, refused},
		"a string":                               {`"id"`, refused},
		"a second object":                        {`{"id":"a"}{"id":"b"}`, refused},
		"a second object after a repeated field": {`{"id":"a","id":"b"}{}`, refused},
		"a cut body":                             {`{"id":"a","id":"b"`, refused},
		"nested past the decoder's bound":        {deep(20000), refused},
	} {
		var got body
		err := decodeStrict([]byte(c.in), &got)
		switch c.want {
		case odd:
			if !errors.Is(err, errKeys) {
				t.Errorf("%s: %v, want errKeys", name, err)
			}
		case refused:
			if err == nil || errors.Is(err, errKeys) {
				t.Errorf("%s: %v, want the earlier refusal", name, err)
			}
		default:
			if err != nil || !reflect.DeepEqual(got, c.want) {
				t.Errorf("%s: %+v %v, want %+v", name, got, err, c.want)
			}
		}
	}
}

// oddBodies are bodies that name field twice or in another case, the two
// together too. head is the body's other fields, each with its comma.
func oddBodies(field, value, head string) map[string]string {
	other := strings.ToUpper(field)
	return map[string]string{
		"twice, null last":             fmt.Sprintf(`{%s%q:%s,%q:null}`, head, field, value, field),
		"twice, the same":              fmt.Sprintf(`{%s%q:%s,%q:%s}`, head, field, value, field, value),
		"another case":                 fmt.Sprintf(`{%s%q:%s}`, head, other, value),
		"exact and another case":       fmt.Sprintf(`{%s%q:%s,%q:null}`, head, field, value, other),
		"another case, exact and null": fmt.Sprintf(`{%s%q:null,%q:%s,%q:null}`, head, other, field, value, field),
	}
}

// Every route that takes a body, by routes.txt: a new one fails here until it
// has a case. An operator or member route names one field of its body and
// answers keysMessage. The routes that keep their own text (whole) get a body
// that is taken but for the field, so that the refusal can only be the
// rule's. The routes with an empty body refuse any field and a null body, and
// the token route reads a form.
func TestEveryBodyRouteRefusesOddKeys(t *testing.T) {
	type whole struct {
		head, field, value string // the body
		bearer, version    string // the peer's credential and version header
		taken              string // the code of the complete body's answer, "" for a 200
	}
	type empty struct{}
	type form struct{}
	e := setupLife(t)
	nonce := newNonce(t)
	secret := func(prefix string) string { return `"` + prefix + strings.Repeat("A", 43) + `"` }
	peer := fmt.Sprintf(`"version":1,"hub_id":%q,"nonce":%q,`, coordHub, nonce)
	step := func(action string) string { return AttemptsPath + "/{id}/" + action }
	cases := map[string]any{
		opapi.LegacyCredentialsPath: "hub_id", opapi.LegacyCredentialRotatePath: "hub_id", opapi.LegacyCredentialRevokePath: "id",
		opapi.CredentialsPath: "hub_id", opapi.CredentialRotatePath: "hub_id", opapi.CredentialRevokePath: "id",
		opapi.ArchitectCredentialsPath: "label", opapi.ArchitectCredentialRevokePath: "id",
		opapi.EscalationAnswerPath: "id", opapi.ForgeIdentitySetPath: "project_id", opapi.ForgeIdentityRemovePath: "project_id",
		opapi.InvitationsPath: "purpose", opapi.InvitationRevokePath: "id",
		opapi.MemberEndSessionPath: "session_id", opapi.MemberNudgePath: "team_id", opapi.MemberPausePath: "team_id",
		opapi.MemberResumePath: "team_id", opapi.MemberRemovePath: "agent_id", opapi.MemberRestorePath: "agent_id",
		opapi.TeamDirectionsPath: "team_id", opapi.TeamGrantsPath: "id", opapi.TeamPausePath: "team_id",
		opapi.TeamRegisterPath: "id", opapi.TeamRenamePath: "team_id", opapi.TeamResumePath: "team_id",
		opapi.TeamToolchainPath: "team_id", opapi.TeamsPath: "name",

		AttemptsPath: "worker_agent_id", ClaimPath: "expected_revision", step("accept"): "instruction_digest",
		step("answer"): "text", step("confirm-delivery"): "result_seq", step("finalize"): "result_seq",
		step("handoff"): "handoff", step("release"): "target", step("review"): "result_seq", step("settle"): "request_key",
		step("stop"): "reason", step("work"): "intent",
		AutomationsPath: "attempt_id", CapabilitiesPath: "capabilities", EscalationsPath: "category", HoldsPath: "kind",
		InboxAckPath: "ids", PauseObeyedPath: "paused_at", PullsPath: "host", TeamNamePath: "client", TurnsPath: "id",

		step("confirm-stop"): empty{}, step("decline"): empty{}, step("withdraw"): empty{}, LeavePath: empty{}, EndStepPath: empty{},
		TokenPath: form{},

		ChallengesPath:         whole{field: "agent_id", value: `"nobody"`, taken: "identity_link_required"},
		InvitationBeginPath:    whole{field: "code", value: secret("aci1_"), taken: "invitation_invalid"},
		InvitationCompletePath: whole{head: `"challenge_id":"nothing","receipt":` + secret("amr1_") + `,`, field: "code", value: secret("aci1_"), taken: "invitation_invalid"},
		IntrospectPath:         whole{head: peer, field: "handle", value: secret("acs1_"), bearer: e.bearer, version: VersionHeader},
		CoordinationPath:       whole{head: peer, field: "proof", value: secret("acp1_"), bearer: e.bearer, version: CoordinationVersionHeader},
	}
	raw, err := os.ReadFile(routesFile)
	if err != nil {
		t.Fatal(err)
	}
	send := func(path, contentType, bearer, version, body string) reply {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, e.url(strings.Replace(path, "{id}", "attempt-1", 1)), strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", contentType)
		req.Header.Set("Idempotency-Key", "odd-keys")
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		if version != "" {
			req.Header.Set(version, "1")
		}
		resp, err := e.client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := reply{status: resp.StatusCode, header: resp.Header}
		_ = json.NewDecoder(resp.Body).Decode(&out.body)
		return out
	}
	before := e.dump(t)
	routes := 0
	for line := range strings.Lines(string(raw)) {
		path, ok := strings.CutPrefix(strings.TrimSpace(line), http.MethodPost+" ")
		if !ok {
			continue
		}
		routes++
		c, ok := cases[path]
		if !ok {
			t.Errorf("POST %s takes a body and has no case here", path)
			continue
		}
		delete(cases, path)
		contentType, bearer, version, says, bodies := "application/json", e.worker.token, "", "", map[string]string{}
		if strings.HasPrefix(path, "/v1/admin/") {
			bearer = e.opToken
		}
		switch c := c.(type) {
		case string:
			says, bodies = keysMessage, oddBodies(c, "null", "")
			if r := send(path, contentType, bearer, "", fmt.Sprintf(`{%q:null}`, c)); r.body["message"] == keysMessage {
				t.Errorf("POST %s: %s once: %v", path, c, r.body)
			}
		case empty:
			bodies = oddBodies("id", "null", "")
			bodies["null for the object"] = "null"
		case form:
			contentType = "application/x-www-form-urlencoded"
			bodies["twice"] = "grant_type=a&grant_type=a"
		case whole:
			bearer, version = c.bearer, c.version
			bodies = oddBodies(c.field, c.value, c.head)
			r := send(path, contentType, bearer, version, fmt.Sprintf(`{%s%q:%s}`, c.head, c.field, c.value))
			if code, _ := r.body["code"].(string); code != c.taken || (c.taken == "") != (r.status == http.StatusOK) {
				t.Errorf("POST %s: the complete body: %d %v, want the code %q", path, r.status, r.body, c.taken)
			}
		}
		for name, b := range bodies {
			r := send(path, contentType, bearer, version, b)
			message, _ := r.body["message"].(string)
			if r.status != http.StatusBadRequest || r.body["code"] != "invalid_request" || (says != "" && message != says) || strings.Contains(message, "AAAA") {
				t.Errorf("POST %s, %s: %d %v", path, name, r.status, r.body)
			}
		}
	}
	for path := range cases {
		t.Errorf("%s has a case here and is no POST route of %s", path, routesFile)
	}
	if routes == 0 {
		t.Fatal("no route was walked")
	}
	e.same(t, "the refused bodies", before)
}

// The odd bodies on two whole requests, one of an operator route and one of a
// member route: nothing changes. Then the same requests, well formed, are
// taken.
func TestOddKeysChangeNothing(t *testing.T) {
	e := setupLife(t)
	id := e.worker.agent.ID
	e.mustRemove(t, id)
	before := e.dump(t)
	for name, b := range oddBodies("agent_id", `"`+id+`"`, fmt.Sprintf(`"team_id":%q,`, e.team.ID)) {
		r := e.adminCall(t, http.MethodPost, opapi.MemberRestorePath, e.opToken, nil, json.RawMessage(b), nil)
		if r.status != http.StatusBadRequest || r.body["message"] != keysMessage {
			t.Errorf("restore, %s: %d %s", name, r.status, r.raw)
		}
	}
	report := `[{"host":"git.example.test","kind":"gitea","account":"indep","repositories":[]}]`
	bodies := oddBodies("capabilities", report, "")
	bodies["an entry in another case"] = `{"capabilities":[{"HOST":"git.example.test","kind":"gitea","account":"indep","repositories":[]}]}`
	bodies["an entry's field twice"] = `{"capabilities":[{"host":"x","host":"git.example.test","kind":"gitea","account":"indep","repositories":[]}]}`
	for name, b := range bodies {
		r := e.call(t, e.indep.token, CapabilitiesPath, "", json.RawMessage(b))
		if r.status != http.StatusBadRequest || r.body["code"] != "invalid_request" || r.body["message"] != keysMessage {
			t.Errorf("capabilities, %s: %d %s", name, r.status, r.raw)
		}
	}
	e.same(t, "the refused bodies", before)
	if r := e.call(t, e.indep.token, CapabilitiesPath, "", json.RawMessage(`{"capabilities":`+report+`}`)); r.status != http.StatusOK {
		t.Errorf("capabilities, well formed: %d %s", r.status, r.raw)
	}
	e.mustRestore(t, id, false)
}

// An unknown field beside a repeated one gets the refusal of today, on both
// kinds of routes.
func TestUnknownFieldComesFirst(t *testing.T) {
	e := setupLife(t)
	r := e.adminCall(t, http.MethodPost, opapi.MemberRestorePath, e.opToken, nil, json.RawMessage(`{"agent_id":"a","agent_id":"b","x":1}`), nil)
	if r.status != http.StatusBadRequest || r.body["message"] != "the body is not the route's JSON object" {
		t.Errorf("an operator route: %d %s", r.status, r.raw)
	}
	r = e.call(t, e.indep.token, InboxAckPath, "k", json.RawMessage(`{"ids":[],"ids":[],"x":1}`))
	if r.status != http.StatusBadRequest || r.body["message"] != sessionRefusals["invalid_request"].message {
		t.Errorf("a member route: %d %s", r.status, r.raw)
	}
}

// bodyReaders are the functions a handler gives its body's type to, with the
// argument that is the type. readers are the functions that may read JSON in
// this package: decodeStrict and its walk, and the reader of the hub's
// answer.
var (
	bodyReaders = map[string]int{"decodeStrict": 1, "adminBody": 2, "stepRequest": 3, "stepRequestMax": 3}
	jsonReaders = map[string]bool{"decodeStrict": true, "reviewGatesRecord": true}
)

// Every type a body is decoded into spells its fields inside fieldShape and
// holds no map, interface or raw value, whose keys are not fields: the walk
// after Decode relies on both. The types come from the source, so a new one
// is read too. No function but jsonReaders decodes JSON: a route's own reader
// would leave the rule out.
func TestBodyTypesHaveExactKeys(t *testing.T) {
	g := loadServer(t)
	found := 0
	for _, f := range g.files {
		for _, decl := range f.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := fn.Name.Name
			ast.Inspect(fn, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					if o, ok := g.info.Uses[id].(*types.Func); ok && o.Pkg() != nil && o.Pkg().Path() == "encoding/json" &&
						(o.Name() == "NewDecoder" || o.Name() == "Unmarshal") && !jsonReaders[name] {
						t.Errorf("%s: %s reads JSON by itself", g.fset.Position(id.Pos()), name)
					}
				}
				call, ok := n.(*ast.CallExpr)
				if !ok {
					return true
				}
				called := ""
				switch fun := call.Fun.(type) {
				case *ast.Ident:
					called = fun.Name
				case *ast.SelectorExpr:
					called = fun.Sel.Name
				}
				at, ok := bodyReaders[called]
				if !ok {
					return true
				}
				arg := call.Args[at]
				if id, ok := arg.(*ast.Ident); ok {
					// A reader hands on its caller's; nil is a route with no body.
					if _, reader := bodyReaders[name]; !reader && id.Name != "nil" {
						t.Errorf("%s: %s gives %s a body this test cannot read", g.fset.Position(arg.Pos()), name, called)
					}
					return true
				}
				ref, ok := arg.(*ast.UnaryExpr)
				if !ok {
					t.Errorf("%s: %s gives %s a body this test cannot read", g.fset.Position(arg.Pos()), name, called)
					return true
				}
				if name == "emptyObject" { // refuses every field
					return true
				}
				found++
				checkBodyType(t, name, g.info.Uses[ref.X.(*ast.Ident)].Type(), map[types.Type]bool{})
				return true
			})
		}
	}
	if found < 40 {
		t.Fatalf("only %d bodies found; the test is not looking at the handlers", found)
	}
}

func checkBodyType(t *testing.T, at string, ty types.Type, seen map[types.Type]bool) {
	t.Helper()
	if seen[ty] {
		return
	}
	seen[ty] = true
	switch u := ty.Underlying().(type) {
	case *types.Pointer:
		checkBodyType(t, at, u.Elem(), seen)
	case *types.Slice:
		if types.TypeString(ty, nil) == "encoding/json.RawMessage" {
			t.Errorf("%s is a raw value", at)
			return
		}
		checkBodyType(t, at+"[]", u.Elem(), seen)
	case *types.Array:
		checkBodyType(t, at+"[]", u.Elem(), seen)
	case *types.Struct:
		if types.TypeString(ty, nil) == "time.Time" {
			return
		}
		for i := range u.NumFields() {
			if !u.Field(i).Exported() {
				continue
			}
			key, _, _ := strings.Cut(reflect.StructTag(u.Tag(i)).Get("json"), ",")
			if !fieldShape.MatchString(key) {
				t.Errorf("%s.%s is spelled %q in the body, outside %s", at, u.Field(i).Name(), key, fieldShape)
			}
			checkBodyType(t, at+"."+key, u.Field(i).Type(), seen)
		}
	case *types.Basic:
	default:
		t.Errorf("%s is a %s, whose keys are not fields", at, ty)
	}
}
