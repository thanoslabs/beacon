// Package slacktest is a fake Slack for tests. It implements the parts of the
// Slack Web API that Beacon calls, checks requests the way Slack documents
// them, and remembers the messages it was sent.
//
// It is not Slack: it proves that Beacon sends what the documentation
// describes, not that Slack accepts it.
package slacktest

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// Message is a message as the fake Slack holds it.
type Message struct {
	Channel string
	TS      string
	Text    string
	Blocks  []map[string]any
	// Updates counts how many times chat.update changed the message.
	Updates int
}

// JSON returns the blocks encoded, for searching their content.
func (m Message) JSON() string {
	b, _ := json.Marshal(m.Blocks)
	return string(b)
}

// Call is one request to a Web API method.
type Call struct {
	Method string
	Body   map[string]any
}

// Failure makes the fake Slack fail a call.
type Failure struct {
	// Status is an HTTP status to answer with, such as 429 or 503.
	Status int
	// RetryAfter is the value of the Retry-After header, if any.
	RetryAfter string
	// Error is an error code to answer with in a 200 response, such as
	// "channel_not_found".
	Error string
}

// Server is a fake Slack.
type Server struct {
	// URL is the base URL to use as the Slack API URL.
	URL string

	token string

	mu sync.Mutex
	// users maps the email address of each member to their user ID.
	users map[string]string
	// profiles maps the user ID of each member to their profile.
	profiles map[string]Profile
	channels map[string]string
	messages map[string]*Message
	order    []string
	calls    []Call
	failures map[string][]Failure
	holds    []*hold
	// userGroups maps the ID of each user group to its members.
	userGroups map[string][]string
	seq        int
	// triggers holds the trigger IDs of the interactions sent, and whether
	// each has been used to open a view.
	triggers map[string]bool
	views    []View

	responses []map[string]any
}

// New starts a fake Slack that accepts the given bot token and has one
// channel, named "alerts", with the ID "C0ALERTS". It stops when the test
// ends.
func New(t testing.TB, token string) *Server {
	t.Helper()
	s := &Server{
		token:      token,
		users:      map[string]string{},
		profiles:   map[string]Profile{},
		channels:   map[string]string{"alerts": "C0ALERTS", "C0ALERTS": "C0ALERTS"},
		messages:   map[string]*Message{},
		failures:   map[string][]Failure{},
		userGroups: map[string][]string{},
		triggers:   map[string]bool{},
	}
	srv := httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(srv.Close)
	s.URL = srv.URL
	return s
}

// AddChannel gives the workspace another channel, with a name and an ID.
func (s *Server) AddChannel(name, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.channels[name], s.channels[id] = id, id
}

// AddUser gives the workspace a member with an email address and a user ID,
// such as "U0ADA". The member can be found by the address and be sent direct
// messages.
func (s *Server) AddUser(email, id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.users[strings.ToLower(email)] = id
}

// AddUserGroup gives the workspace a user group with an ID, such as
// "S0ONCALL", and its members.
func (s *Server) AddUserGroup(id string, members ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.userGroups[id] = members
}

// UserGroup returns the members of a user group.
func (s *Server) UserGroup(id string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.userGroups[id])
}

// Profile is what a member is called in the workspace. Slack guarantees
// none of the fields.
type Profile struct {
	DisplayName string
	RealName    string
	Handle      string
}

// SetProfile gives the workspace a member with a user ID and a profile, or
// changes the profile of one it has. A member needs no email address to
// have a profile: users.info finds them by ID.
func (s *Server) SetProfile(id string, p Profile) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.profiles[id] = p
}

// RemoveUser takes a member out of the workspace, as deactivating them does.
func (s *Server) RemoveUser(email string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.users, strings.ToLower(email))
}

// DM returns the ID of the direct message conversation between the app and
// a member: where a message posted to the member's user ID lands.
func DM(userID string) string { return "D" + strings.TrimPrefix(userID, "U") }

// Fail makes the next calls to method fail, one failure per call, in order.
func (s *Server) Fail(method string, failures ...Failure) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failures[method] = append(s.failures[method], failures...)
}

// Messages returns the messages in the order they were posted.
func (s *Server) Messages() []Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Message, 0, len(s.order))
	for _, key := range s.order {
		if m, ok := s.messages[key]; ok {
			out = append(out, *m)
		}
	}
	return out
}

// Calls returns the requests made to method, including the ones that failed.
func (s *Server) Calls(method string) []Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Call
	for _, c := range s.calls {
		if c.Method == method {
			out = append(out, c)
		}
	}
	return out
}

// Delete removes a message, as a person deleting it in Slack would.
func (s *Server) Delete(channel, ts string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.messages, channel+":"+ts)
}

// hold is a call that is kept waiting.
type hold struct {
	method, contains string
	arrived          chan struct{}
	release          chan struct{}
}

// Hold keeps the next call of method whose body contains the text waiting,
// as a slow Slack would, until release is called. arrived is closed when
// the call comes. A call whose sender goes away meanwhile, as a process
// that is killed, is dropped: nothing is posted.
func (s *Server) Hold(method, contains string) (arrived <-chan struct{}, release func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	h := &hold{method: method, contains: contains, arrived: make(chan struct{}), release: make(chan struct{})}
	s.holds = append(s.holds, h)
	return h.arrived, sync.OnceFunc(func() { close(h.release) })
}

// held takes the hold that a call matches, if one does.
func (s *Server) held(method string, raw []byte) *hold {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i, h := range s.holds {
		if h.method == method && strings.Contains(string(raw), h.contains) {
			s.holds = append(s.holds[:i], s.holds[i+1:]...)
			return h
		}
	}
	return nil
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	method := strings.TrimPrefix(r.URL.Path, "/")
	raw, _ := io.ReadAll(r.Body)
	if h := s.held(method, raw); h != nil {
		close(h.arrived)
		select {
		case <-h.release:
		case <-r.Context().Done():
			return
		}
	}
	var body map[string]any
	_ = json.Unmarshal(raw, &body)
	// users.lookupByEmail is documented with its arguments in the query or
	// in a form, not as JSON.
	if method == "users.lookupByEmail" {
		body = map[string]any{"email": lookupEmail(r, raw)}
	}
	// So is users.info.
	if method == "users.info" {
		body = map[string]any{"user": r.URL.Query().Get("user")}
	}

	// usergroups.users.update takes a form, with the users as one string.
	form := strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded")
	if values, err := url.ParseQuery(string(raw)); method == "usergroups.users.update" && form && err == nil {
		body = map[string]any{"usergroup": values.Get("usergroup"), "users": values.Get("users")}
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if strings.HasPrefix(method, "response/") {
		s.responses = append(s.responses, body)
		reply(w, map[string]any{"ok": true})
		return
	}
	s.calls = append(s.calls, Call{Method: method, Body: body})

	if queue := s.failures[method]; len(queue) > 0 {
		f := queue[0]
		s.failures[method] = queue[1:]
		if f.Status != 0 {
			if f.RetryAfter != "" {
				w.Header().Set("Retry-After", f.RetryAfter)
			}
			w.WriteHeader(f.Status)
			return
		}
		reply(w, map[string]any{"ok": false, "error": f.Error})
		return
	}

	switch {
	case method == "users.lookupByEmail" && r.Header.Get("Authorization") == "Bearer "+s.token:
		reply(w, s.lookupByEmail(r, body))
	case method == "users.info" && r.Header.Get("Authorization") == "Bearer "+s.token:
		reply(w, s.info(r, body))
	case r.Method != http.MethodPost:
		w.WriteHeader(http.StatusMethodNotAllowed)
	case r.Header.Get("Authorization") != "Bearer "+s.token:
		reply(w, map[string]any{"ok": false, "error": "invalid_auth"})
	case method == "usergroups.users.update" && form:
		reply(w, s.updateUserGroup(body))
	case !strings.HasPrefix(r.Header.Get("Content-Type"), "application/json"):
		reply(w, map[string]any{"ok": false, "error": "invalid_form_data"})
	case body == nil:
		reply(w, map[string]any{"ok": false, "error": "invalid_json"})
	case method == "chat.postMessage":
		reply(w, s.postMessage(body))
	case method == "chat.update":
		reply(w, s.update(body))
	case method == "views.open":
		reply(w, s.openView(body))
	default:
		reply(w, map[string]any{"ok": false, "error": "unknown_method"})
	}
}

// updateUserGroup answers usergroups.users.update, which replaces the
// members of a group. An empty list is refused, and so is anybody who is
// not a member of the workspace.
func (s *Server) updateUserGroup(body map[string]any) map[string]any {
	id, _ := body["usergroup"].(string)
	list, _ := body["users"].(string)
	if _, ok := s.userGroups[id]; !ok {
		return map[string]any{"ok": false, "error": "no_such_subteam"}
	}
	if list == "" {
		return map[string]any{"ok": false, "error": "no_users_provided"}
	}
	users := strings.Split(list, ",")
	for _, user := range users {
		if !s.member(user) {
			return map[string]any{"ok": false, "error": "invalid_users"}
		}
	}
	s.userGroups[id] = users
	return map[string]any{"ok": true, "usergroup": map[string]any{"id": id, "users": users, "user_count": len(users)}}
}

// lookupEmail reads the email argument of users.lookupByEmail from where
// Slack documents it: the query, or a form body. A JSON body is not read.
func lookupEmail(r *http.Request, raw []byte) string {
	if email := r.URL.Query().Get("email"); email != "" {
		return email
	}
	if strings.HasPrefix(r.Header.Get("Content-Type"), "application/x-www-form-urlencoded") {
		if form, err := url.ParseQuery(string(raw)); err == nil {
			return form.Get("email")
		}
	}
	return ""
}

func (s *Server) lookupByEmail(r *http.Request, body map[string]any) map[string]any {
	email, _ := body["email"].(string)
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		return map[string]any{"ok": false, "error": "invalid_post_type"}
	}
	if email == "" {
		return map[string]any{"ok": false, "error": "invalid_arguments"}
	}
	id, ok := s.users[strings.ToLower(email)]
	if !ok {
		return map[string]any{"ok": false, "error": "users_not_found"}
	}
	return map[string]any{"ok": true, "user": map[string]any{
		"id": id, "team_id": "T0FAKE", "deleted": false, "is_bot": false, "profile": map[string]any{"email": email},
	}}
}

// info answers users.info: the member with the user ID, or user_not_found.
func (s *Server) info(r *http.Request, body map[string]any) map[string]any {
	id, _ := body["user"].(string)
	if r.Method != http.MethodGet && r.Method != http.MethodPost {
		return map[string]any{"ok": false, "error": "invalid_post_type"}
	}
	p, known := s.profiles[id]
	if !known && !s.member(id) {
		return map[string]any{"ok": false, "error": "user_not_found"}
	}
	return map[string]any{"ok": true, "user": map[string]any{
		"id": id, "team_id": "T0FAKE", "name": p.Handle, "real_name": p.RealName, "deleted": false, "is_bot": false,
		"profile": map[string]any{"display_name": p.DisplayName, "real_name": p.RealName},
	}}
}

// member reports whether id is the user ID of a member.
func (s *Server) member(id string) bool {
	for _, known := range s.users {
		if known == id {
			return true
		}
	}
	return false
}

func (s *Server) postMessage(body map[string]any) map[string]any {
	name, _ := body["channel"].(string)
	channel, ok := s.channels[name]
	if !ok && s.member(name) {
		// A user ID as the channel opens the direct message conversation
		// between the app and the member, and the answer names that
		// conversation.
		channel, ok = DM(name), true
		s.channels[channel] = channel
	}
	if !ok {
		return map[string]any{"ok": false, "error": "channel_not_found"}
	}
	m, errCode := content(body)
	if errCode != "" {
		return map[string]any{"ok": false, "error": errCode}
	}
	s.seq++
	m.Channel, m.TS = channel, fmt.Sprintf("1700000000.%06d", s.seq)
	key := channel + ":" + m.TS
	s.messages[key] = &m
	s.order = append(s.order, key)
	return map[string]any{"ok": true, "channel": channel, "ts": m.TS}
}

func (s *Server) update(body map[string]any) map[string]any {
	channel, _ := body["channel"].(string)
	ts, _ := body["ts"].(string)
	// chat.update takes a channel ID, not a name.
	if s.channels[channel] != channel {
		return map[string]any{"ok": false, "error": "channel_not_found"}
	}
	old, ok := s.messages[channel+":"+ts]
	if !ok {
		return map[string]any{"ok": false, "error": "message_not_found"}
	}
	m, errCode := content(body)
	if errCode != "" {
		return map[string]any{"ok": false, "error": errCode}
	}
	m.Channel, m.TS, m.Updates = channel, ts, old.Updates+1
	s.messages[channel+":"+ts] = &m
	return map[string]any{"ok": true, "channel": channel, "ts": ts}
}

// content reads the text and blocks of a request and checks them against the
// limits in the Block Kit reference.
func content(body map[string]any) (Message, string) {
	var m Message
	m.Text, _ = body["text"].(string)
	rawBlocks, _ := body["blocks"].([]any)
	if m.Text == "" && len(rawBlocks) == 0 {
		return m, "no_text"
	}
	for _, rb := range rawBlocks {
		b, ok := rb.(map[string]any)
		if !ok || !validBlock(b) {
			return m, "invalid_blocks"
		}
		m.Blocks = append(m.Blocks, b)
	}
	return m, ""
}

func validBlock(b map[string]any) bool {
	elements, _ := b["elements"].([]any)
	switch b["type"] {
	case "section":
		return validText(b["text"], 3000, "mrkdwn", "plain_text")
	case "context":
		if len(elements) < 1 || len(elements) > 10 {
			return false
		}
		for _, e := range elements {
			if !validText(e, 3000, "mrkdwn", "plain_text") {
				return false
			}
		}
		return true
	case "actions":
		if len(elements) < 1 || len(elements) > 25 {
			return false
		}
		seen := map[string]bool{}
		for _, e := range elements {
			btn, ok := e.(map[string]any)
			if !ok || btn["type"] != "button" || !validText(btn["text"], 75, "plain_text") {
				return false
			}
			actionID, _ := btn["action_id"].(string)
			value, _ := btn["value"].(string)
			style, _ := btn["style"].(string)
			if actionID == "" || len(actionID) > 255 || seen[actionID] || len(value) > 2000 ||
				(style != "" && style != "primary" && style != "danger") {
				return false
			}
			seen[actionID] = true
		}
		return true
	default:
		return false
	}
}

func validText(v any, maxLen int, types ...string) bool {
	t, ok := v.(map[string]any)
	if !ok {
		return false
	}
	s, _ := t["text"].(string)
	if s == "" || len([]rune(s)) > maxLen {
		return false
	}
	for _, typ := range types {
		if t["type"] == typ {
			return true
		}
	}
	return false
}

func reply(w http.ResponseWriter, body map[string]any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(body)
}

// User is a person in the fake Slack workspace.
type User struct {
	ID       string
	Username string
}

// Responses returns the messages Beacon sent through the response URL of an
// interaction, which Slack shows to the person who pressed the button.
func (s *Server) Responses() []map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]map[string]any(nil), s.responses...)
}

// InteractionBody returns the body Slack sends when user presses the button
// with the given action ID on m: a form with one field, payload, holding a
// block_actions payload as JSON. The test fails if m has no such button.
func (s *Server) InteractionBody(t testing.TB, m Message, actionID string, user User) []byte {
	t.Helper()
	value, found := "", false
	for _, b := range m.Blocks {
		elements, _ := b["elements"].([]any)
		for _, e := range elements {
			if btn, ok := e.(map[string]any); ok && btn["action_id"] == actionID {
				value, _ = btn["value"].(string)
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("the message has no button with action ID %q: %s", actionID, m.JSON())
	}
	s.mu.Lock()
	s.seq++
	n := s.seq
	trigger := fmt.Sprintf("%d.1.abc", n)
	s.triggers[trigger] = false
	s.mu.Unlock()

	payload, err := json.Marshal(map[string]any{
		"type":       "block_actions",
		"team":       map[string]any{"id": "T0FAKE", "domain": "fake"},
		"user":       map[string]any{"id": user.ID, "username": user.Username, "team_id": "T0FAKE"},
		"api_app_id": "A0FAKE",
		"token":      "deprecated-verification-token",
		"container":  map[string]any{"type": "message", "message_ts": m.TS, "channel_id": m.Channel, "is_ephemeral": false},
		"trigger_id": trigger,
		"channel":    map[string]any{"id": m.Channel, "name": "alerts"},
		"message":    map[string]any{"type": "message", "ts": m.TS, "text": m.Text},
		// A real response URL is on hooks.slack.com.
		"response_url": fmt.Sprintf("%s/response/%d", s.URL, n),
		"actions": []map[string]any{{
			"action_id": actionID,
			"block_id":  "b1",
			"text":      map[string]any{"type": "plain_text", "text": "Button", "emoji": true},
			"value":     value,
			"type":      "button",
			"action_ts": "1700000000.000000",
		}},
	})
	if err != nil {
		t.Fatalf("encode payload: %v", err)
	}
	return []byte(url.Values{"payload": {string(payload)}}.Encode())
}

// Sign returns the values of the X-Slack-Request-Timestamp and
// X-Slack-Signature headers for a body sent at the given time, computed the
// way Slack documents.
func Sign(signingSecret string, at time.Time, body []byte) (timestamp, signature string) {
	timestamp = strconv.FormatInt(at.Unix(), 10)
	mac := hmac.New(sha256.New, []byte(signingSecret))
	mac.Write([]byte("v0:" + timestamp + ":"))
	mac.Write(body)
	return timestamp, "v0=" + hex.EncodeToString(mac.Sum(nil))
}

// Click presses a button on m as user: it sends the signed interaction to
// requestURL, the interactions endpoint of Beacon, and returns the status of
// the answer.
func (s *Server) Click(t testing.TB, requestURL, signingSecret string, m Message, actionID string, user User) int {
	t.Helper()
	body := s.InteractionBody(t, m, actionID, user)
	req, err := http.NewRequest(http.MethodPost, requestURL, strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	timestamp, signature := Sign(signingSecret, time.Now(), body)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Slack-Request-Timestamp", timestamp)
	req.Header.Set("X-Slack-Signature", signature)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("send interaction: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // test helper
	_, _ = io.Copy(io.Discard, resp.Body)
	return resp.StatusCode
}

// View is a modal that Beacon opened with views.open.
type View struct {
	TriggerID string
	View      map[string]any
}

// Views returns the modals Beacon opened, in order.
func (s *Server) Views() []View {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]View(nil), s.views...)
}

// openView answers views.open. A trigger is used once, and only a trigger
// that came with an interaction is accepted. The view is checked against
// the limits of the reference of modals and of input blocks.
func (s *Server) openView(body map[string]any) map[string]any {
	trigger, _ := body["trigger_id"].(string)
	used, issued := s.triggers[trigger]
	switch {
	case !issued:
		return map[string]any{"ok": false, "error": "invalid_trigger_id"}
	case used:
		return map[string]any{"ok": false, "error": "exchanged_trigger_id"}
	}
	v, _ := body["view"].(map[string]any)
	if !validView(v) {
		return map[string]any{"ok": false, "error": "invalid_arguments"}
	}
	s.triggers[trigger] = true
	s.views = append(s.views, View{TriggerID: trigger, View: v})
	return map[string]any{"ok": true, "view": map[string]any{"id": fmt.Sprintf("V%d", len(s.views))}}
}

func validView(v map[string]any) bool {
	if v == nil || v["type"] != "modal" || !validText(v["title"], 24, "plain_text") {
		return false
	}
	for _, button := range []string{"submit", "close"} {
		if v[button] != nil && !validText(v[button], 24, "plain_text") {
			return false
		}
	}
	callback, _ := v["callback_id"].(string)
	metadata, _ := v["private_metadata"].(string)
	blocks, _ := v["blocks"].([]any)
	if len(callback) > 255 || len(metadata) > 3000 || len(blocks) < 1 || len(blocks) > 100 {
		return false
	}
	inputs := 0
	for _, rb := range blocks {
		b, _ := rb.(map[string]any)
		if b == nil || b["type"] != "input" {
			if b == nil || !validBlock(b) {
				return false
			}
			continue
		}
		inputs++
		blockID, _ := b["block_id"].(string)
		element, _ := b["element"].(map[string]any)
		if len(blockID) > 255 || !validText(b["label"], 2000, "plain_text") || (b["hint"] != nil && !validText(b["hint"], 2000, "plain_text")) || element == nil {
			return false
		}
		actionID, _ := element["action_id"].(string)
		maxLength, _ := element["max_length"].(float64)
		if element["type"] != "plain_text_input" || len(actionID) > 255 || maxLength < 0 || maxLength > 3000 {
			return false
		}
	}
	// A modal with an input block must have a submit button.
	return inputs == 0 || v["submit"] != nil
}

// Submit submits view as user, with value typed into its one text field,
// to requestURL, signed: the view_submission that Slack sends. It returns
// the status and the body of the answer.
func (s *Server) Submit(t testing.TB, requestURL, signingSecret string, v View, user User, value string) (int, map[string]any) {
	t.Helper()
	values := map[string]any{}
	blocks, _ := v.View["blocks"].([]any)
	for _, rb := range blocks {
		b, _ := rb.(map[string]any)
		if b["type"] != "input" {
			continue
		}
		element, _ := b["element"].(map[string]any)
		blockID, _ := b["block_id"].(string)
		actionID, _ := element["action_id"].(string)
		values[blockID] = map[string]any{actionID: map[string]any{"type": "plain_text_input", "value": value}}
	}
	view := map[string]any{}
	for k, val := range v.View {
		view[k] = val
	}
	view["id"] = "V0FAKE"
	view["state"] = map[string]any{"values": values}
	payload, err := json.Marshal(map[string]any{
		"type":       "view_submission",
		"team":       map[string]any{"id": "T0FAKE", "domain": "fake"},
		"user":       map[string]any{"id": user.ID, "username": user.Username, "name": user.Username, "team_id": "T0FAKE"},
		"api_app_id": "A0FAKE",
		"token":      "deprecated-verification-token",
		"trigger_id": v.TriggerID + ".submit",
		"view":       view,
	})
	if err != nil {
		t.Fatalf("encode payload: %v", err)
	}
	body := []byte(url.Values{"payload": {string(payload)}}.Encode())
	req, err := http.NewRequest(http.MethodPost, requestURL, strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("new request: %v", err)
	}
	timestamp, signature := Sign(signingSecret, time.Now(), body)
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Slack-Request-Timestamp", timestamp)
	req.Header.Set("X-Slack-Signature", signature)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("send view submission: %v", err)
	}
	defer resp.Body.Close() //nolint:errcheck // test helper
	raw, _ := io.ReadAll(resp.Body)
	var answer map[string]any
	if len(strings.TrimSpace(string(raw))) > 0 {
		_ = json.Unmarshal(raw, &answer)
	}
	return resp.StatusCode, answer
}
