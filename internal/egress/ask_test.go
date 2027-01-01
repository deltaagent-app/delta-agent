package egress

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// asker records the questions a gateway raises and answers them as a person
// would: later, through Gateway.Answer.
type asker struct {
	mu     sync.Mutex
	raised []Question
	// known is what Raise answers at once.
	known *Answer
	err   error
	// seen gets every question.
	seen chan Question
}

func (a *asker) raise(_ context.Context, q Question) (*Answer, error) {
	a.mu.Lock()
	a.raised = append(a.raised, q)
	known, err := a.known, a.err
	a.mu.Unlock()
	select {
	case a.seen <- q:
	default:
	}
	return known, err
}

func (a *asker) questions() []Question {
	a.mu.Lock()
	defer a.mu.Unlock()
	return slices.Clone(a.raised)
}

// askFixture is a gateway in Ask first: only listed is open.
func askFixture(t *testing.T, hold time.Duration, names map[string]string) (*fixture, *asker) {
	t.Helper()
	f := newFixture(t, NewSandboxPolicy(false, nil, mustRules(t, "listed.test")), names, echoServer(t))
	a := &asker{seen: make(chan Question, 64)}
	f.gw.Asks = &Asks{Raise: a.raise, Hold: hold}
	f.gw.Reserved = []int{8789}
	f.gw.LocalAddrs = func() []netip.Addr { return []netip.Addr{netip.MustParseAddr("192.168.1.10")} }
	return f, a
}

func connect(host string) string {
	return "CONNECT " + host + " HTTP/1.1\r\nHost: " + host + "\r\n\r\n"
}

// try sends one CONNECT and returns the status line of the answer.
func (f *fixture) try(t *testing.T, host string) <-chan string {
	t.Helper()
	out := make(chan string, 1)
	go func() {
		c, err := net.Dial("unix", f.path)
		if err != nil {
			out <- err.Error()
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(20 * time.Second))
		if _, err := fmt.Fprint(c, connect(host)); err != nil {
			out <- err.Error()
			return
		}
		buf := make([]byte, 2048)
		n, err := c.Read(buf)
		if n == 0 {
			out <- fmt.Sprint(err)
			return
		}
		out <- string(buf[:n])
	}()
	return out
}

func wantAnswer(t *testing.T, got <-chan string, want ...string) {
	t.Helper()
	select {
	case s := <-got:
		for _, w := range want {
			if !strings.Contains(s, w) {
				t.Fatalf("answer %q has no %q", s, w)
			}
		}
	case <-time.After(15 * time.Second):
		t.Fatalf("no answer with %q", want)
	}
}

func seen(t *testing.T, a *asker) Question {
	t.Helper()
	select {
	case q := <-a.seen:
		return q
	case <-time.After(10 * time.Second):
		t.Fatal("no question")
	}
	return Question{}
}

func TestAskHoldsUntilYes(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, map[string]string{"new.test": "93.184.216.34"})
	got := f.try(t, "New.Test.:443")
	if q := seen(t, a); q != (Question{Host: "new.test", Port: 443}) {
		t.Fatalf("question %+v", q)
	}
	select {
	case s := <-got:
		t.Fatalf("answered before anybody did: %q", s)
	case <-time.After(50 * time.Millisecond):
	}
	if d := f.dialed(); len(d) != 0 {
		t.Fatalf("dialed %v before the answer", d)
	}
	if _, err := f.gw.Answer("new.test", 443, Answer{Open: true}); err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, got, "200 Connection Established")
	// It stays open, on that port alone, and is not asked again.
	wantAnswer(t, f.try(t, "new.test:443"), "200")
	if n := len(a.questions()); n != 1 {
		t.Fatalf("%d questions, want 1", n)
	}
	if b := f.blocked(); len(b) != 0 {
		t.Fatalf("noted as refused: %v", b)
	}
	got = f.try(t, "new.test:8443")
	if q := seen(t, a); q.Port != 8443 {
		t.Fatalf("question %+v, want one for the other port", q)
	}
	_, _ = f.gw.Answer("new.test", 8443, Answer{})
	wantAnswer(t, got, "403", askDenied)
}

func TestAskNoIsRemembered(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, map[string]string{"new.test": "93.184.216.34"})
	got := f.try(t, "new.test:443")
	seen(t, a)
	_, _ = f.gw.Answer("new.test", 443, Answer{Reason: "the person said no"})
	wantAnswer(t, got, "403", "the person said no")
	wantAnswer(t, f.try(t, "new.test:443"), "403", "the person said no")
	if n := len(a.questions()); n != 1 {
		t.Fatalf("%d questions, want 1", n)
	}
	if d := f.dialed(); len(d) != 0 {
		t.Fatalf("dialed %v", d)
	}
}

func TestAskLateAnswer(t *testing.T) {
	f, a := askFixture(t, 30*time.Millisecond, map[string]string{"new.test": "93.184.216.34"})
	wantAnswer(t, f.try(t, "new.test:443"), "403", "nobody has answered yet")
	seen(t, a)
	_, _ = f.gw.Answer("new.test", 443, Answer{Open: true})
	wantAnswer(t, f.try(t, "new.test:443"), "200")
}

// Every connection of one host waits for the one question.
func TestAskOnceForManyConnections(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, map[string]string{"new.test": "93.184.216.34"})
	var got []<-chan string
	for range 10 {
		got = append(got, f.try(t, "new.test:443"))
	}
	seen(t, a)
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.gw.Asks.mu.Lock()
		held := f.gw.Asks.held
		f.gw.Asks.mu.Unlock()
		if held == 10 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d connections wait, want 10", held)
		}
		time.Sleep(time.Millisecond)
	}
	_, _ = f.gw.Answer("new.test", 443, Answer{Open: true})
	for _, g := range got {
		wantAnswer(t, g, "200")
	}
	if n := len(a.questions()); n != 1 {
		t.Fatalf("%d questions, want 1", n)
	}
}

// What a person could not open is refused at once, without a question.
func TestAskOnlyWhatCanBeOpened(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, map[string]string{
		"meta.test": "169.254.169.254", "cloud.test": "100.100.100.200", "multi.test": "224.0.0.1",
		"self.test": "127.0.0.1", "own.test": "192.168.1.10", "localhost": "127.0.0.1",
	})
	for host, want := range map[string]string{
		"169.254.169.254:80":              "no task may reach",
		"meta.test:80":                    "no task may reach",
		"cloud.test:80":                   "no task may reach",
		"multi.test:80":                   "no task may reach",
		"[fe80::1]:80":                    "no task may reach",
		"[64:ff9b::a9fe:a9fe]:80":         "no task may reach",
		"self.test:5432":                  "the machine the task runs on",
		"own.test:5432":                   "the machine the task runs on",
		"127.0.0.1:8789":                  "Delta Agent itself",
		"localhost:8789":                  "",
		"192.168.1.10:8789":               "Delta Agent itself",
		"*.evil.test:443":                 askNotAHost,
		"bad_\u00e9.test:443":             "",
		strings.Repeat("a", 300) + ":443": askNotAHost,
	} {
		wantAnswer(t, f.try(t, host), " 4", want)
	}
	wantAnswer(t, f.try(t, "nowhere.test:443"), "502", "no such host")
	if q := a.questions(); len(q) != 0 {
		t.Fatalf("asked %+v", q)
	}
	if d := f.dialed(); len(d) != 0 {
		t.Fatalf("dialed %v", d)
	}
}

// The reserved port and the machine's own addresses stay closed whatever is
// answered.
func TestAnswerNeverOpensWhatIsNeverReached(t *testing.T) {
	f, _ := askFixture(t, 20*time.Second, map[string]string{"meta.test": "169.254.169.254"})
	for _, host := range []string{"169.254.169.254", "127.0.0.1", "meta.test", "192.168.1.10"} {
		if _, err := f.gw.Answer(host, 8789, Answer{Open: true, Private: true}); err != nil {
			t.Fatal(err)
		}
		wantAnswer(t, f.try(t, net.JoinHostPort(host, "8789")), "403")
	}
	for _, host := range []string{"*.test", "a b", "", "x\r\ny", strings.Repeat("a.", 200)} {
		if _, err := f.gw.Answer(host, 443, Answer{Open: true}); err == nil {
			t.Fatalf("opened %q", host)
		}
	}
	if d := f.dialed(); len(d) != 0 {
		t.Fatalf("dialed %v", d)
	}
}

func TestAskSaysPrivate(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, map[string]string{"db.test": "10.0.0.5", "localhost": "127.0.0.1"})
	for host, want := range map[string]Question{
		"db.test:5432":      {Host: "db.test", Port: 5432, Private: true, Address: "10.0.0.5"},
		"10.0.0.6:5432":     {Host: "10.0.0.6", Port: 5432, Private: true, Address: "10.0.0.6"},
		"192.168.1.10:5432": {Host: "192.168.1.10", Port: 5432, Private: true, Own: true, Address: "192.168.1.10"},
		"localhost:5432":    {Host: "localhost", Port: 5432, Private: true, Own: true, Address: "127.0.0.1"},
	} {
		got := f.try(t, host)
		if q := seen(t, a); q != want {
			t.Fatalf("%s: question %+v, want %+v", host, q, want)
		}
		_, _ = f.gw.Answer(want.Host, want.Port, Answer{Open: true, Private: true})
		wantAnswer(t, got, "200")
	}
}

// A name that leads to a private address after a yes about a public one is a
// new question, not an open door.
func TestAskNameChangesDuringTheWait(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, nil)
	var mu sync.Mutex
	addr := "93.184.216.34"
	move := func(to string) { mu.Lock(); addr = to; mu.Unlock() }
	f.gw.Lookup = func(context.Context, string) ([]netip.Addr, error) {
		mu.Lock()
		defer mu.Unlock()
		return []netip.Addr{netip.MustParseAddr(addr)}, nil
	}
	got := f.try(t, "flip.test:443")
	if q := seen(t, a); q.Private {
		t.Fatalf("question %+v", q)
	}
	move("192.168.1.20")
	_, _ = f.gw.Answer("flip.test", 443, Answer{Open: true})
	wantAnswer(t, got, "403", "private network")
	got = f.try(t, "flip.test:443")
	if q := seen(t, a); !q.Private || q.Address != "192.168.1.20" {
		t.Fatalf("question %+v, want a private one", q)
	}
	move("169.254.169.254")
	_, _ = f.gw.Answer("flip.test", 443, Answer{Open: true, Private: true})
	wantAnswer(t, got, "403", "no task may reach")
	if d := f.dialed(); len(d) != 0 {
		t.Fatalf("dialed %v", d)
	}
}

func TestAskLimits(t *testing.T) {
	names := map[string]string{}
	for i := range 2 * maxAskNames {
		names[fmt.Sprintf("h%d.test", i)] = "93.184.216.34"
	}
	f, a := askFixture(t, time.Millisecond, names)
	for i := range maxAskNames {
		wantAnswer(t, f.try(t, fmt.Sprintf("h%d.test:443", i)), "403", "nobody has answered yet")
	}
	wantAnswer(t, f.try(t, fmt.Sprintf("h%d.test:443", maxAskNames)), "403", askNames)
	if n := len(a.questions()); n != maxAskNames {
		t.Fatalf("%d questions, want %d", n, maxAskNames)
	}

	f, a = askFixture(t, 20*time.Second, names)
	var got []<-chan string
	for range maxAskHeld {
		got = append(got, f.try(t, "h0.test:443"))
	}
	deadline := time.Now().Add(10 * time.Second)
	for {
		f.gw.Asks.mu.Lock()
		held := f.gw.Asks.held
		f.gw.Asks.mu.Unlock()
		if held == maxAskHeld {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d connections wait, want %d", held, maxAskHeld)
		}
		time.Sleep(time.Millisecond)
	}
	wantAnswer(t, f.try(t, "h1.test:443"), "403", askTooMany)
	_, _ = f.gw.Answer("h0.test", 443, Answer{})
	for _, g := range got {
		wantAnswer(t, g, "403", askDenied)
	}
	if n := len(a.questions()); n != 1 {
		t.Fatalf("%d questions, want 1", n)
	}
}

// A question that cannot be stored is a refusal, and is tried again.
func TestAskThatCannotBeRaised(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, map[string]string{"new.test": "93.184.216.34"})
	a.err = errors.New("the question could not be stored")
	wantAnswer(t, f.try(t, "new.test:443"), "403", "could not be stored")
	if b := f.blocked(); !slices.Equal(b, []string{"new.test:443"}) {
		t.Fatalf("noted %v", b)
	}
	a.mu.Lock()
	a.err, a.known = nil, &Answer{Open: true}
	a.mu.Unlock()
	wantAnswer(t, f.try(t, "new.test:443"), "200")
}

func TestAskForwardRequest(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, map[string]string{"new.test": "93.184.216.34"})
	done := make(chan error, 1)
	go func() {
		c := f.client()
		c.Transport.(*http.Transport).Proxy = http.ProxyURL(&url.URL{Scheme: "http", Host: "gateway"})
		res, err := c.Get("http://new.test/hello")
		if err == nil {
			defer res.Body.Close()
			if res.StatusCode == http.StatusForbidden {
				err = errors.New("refused")
			}
		}
		done <- err
	}()
	if q := seen(t, a); q.Port != 80 {
		t.Fatalf("question %+v", q)
	}
	_, _ = f.gw.Answer("new.test", 80, Answer{})
	if err := <-done; err == nil || err.Error() != "refused" {
		t.Fatalf("answer %v, want refused", err)
	}
}

// Closing the gateway ends what waits.
func TestAskEndsWithTheGateway(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, map[string]string{"new.test": "93.184.216.34"})
	got := f.try(t, "new.test:443")
	seen(t, a)
	start := time.Now()
	_ = f.srv.Close()
	<-got
	if answer, raised := f.gw.Asks.wait(context.Background(), Question{Host: "x.test", Port: 1}); answer.Open || raised {
		t.Fatalf("a closed gateway asked: %+v", answer)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Fatalf("took %s", d)
	}
}

// Without Asks, or with a policy that is not a sandbox's, nothing is asked.
func TestAskIsOffByDefault(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, map[string]string{"new.test": "93.184.216.34"})
	f.gw.Asks = nil
	wantAnswer(t, f.try(t, "new.test:443"), "403")
	shared := newFixture(t, NewPolicy(mustRules(t, "listed.test")...), map[string]string{"new.test": "93.184.216.34"}, echoServer(t))
	shared.gw.Asks = &Asks{Raise: a.raise}
	wantAnswer(t, shared.try(t, "new.test:443"), "403")
	if q := a.questions(); len(q) != 0 {
		t.Fatalf("asked %+v", q)
	}
}

// Answer says whether a connection was still waiting, which then needs no
// message.
func TestAnswerIsHeard(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, map[string]string{"new.test": "93.184.216.34"})
	got := f.try(t, "new.test:443")
	seen(t, a)
	if heard, err := f.gw.Answer("new.test", 443, Answer{Open: true}); err != nil || !heard {
		t.Fatalf("heard = %v, %v", heard, err)
	}
	wantAnswer(t, got, "200")
	for _, open := range []bool{true, false} {
		if heard, err := f.gw.Answer("quiet.test", 443, Answer{Open: open}); err != nil || heard {
			t.Errorf("nobody waits, heard = %v, %v", heard, err)
		}
	}
}

// Again answers the connections that wait and keeps the question open for the
// next one.
func TestAnswerAgainDecidesNothing(t *testing.T) {
	f, a := askFixture(t, 20*time.Second, map[string]string{"new.test": "93.184.216.34"})
	got := f.try(t, "new.test:443")
	seen(t, a)
	if _, err := f.gw.Answer("new.test", 443, Answer{Reason: "could not ask", Again: true}); err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, got, "403", "could not ask")
	got = f.try(t, "new.test:443")
	seen(t, a)
	if _, err := f.gw.Answer("new.test", 443, Answer{Open: true}); err != nil {
		t.Fatal(err)
	}
	wantAnswer(t, got, "200")
}
