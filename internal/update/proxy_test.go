package update

import (
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

func TestTheProxyForASchemeIsReadFromTheListWindowsKeeps(t *testing.T) {
	for _, c := range []struct {
		name, list, scheme, want string
	}{
		{"one proxy for everything", "127.0.0.1:7890", "https", "http://127.0.0.1:7890"},
		{"one per protocol", "http=one.example:80;https=two.example:443", "https", "http://two.example:443"},
		{"one per protocol, the other one", "http=one.example:80;https=two.example:443", "http", "http://one.example:80"},
		{"the scheme's own wins over the general one", "general.example:8080;https=own.example:8443", "https", "http://own.example:8443"},
		{"the general one when the scheme has none", "ftp=files.example:21 general.example:8080", "https", "http://general.example:8080"},
		{"none for this scheme", "http=one.example:80", "https", ""},
		{"a proxy spoken to over TLS", "https=https://secure.example:443", "https", "https://secure.example:443"},
		{"the protocol's name in capitals", "HTTPS=two.example:443", "https", "http://two.example:443"},
		{"only a SOCKS proxy", "socks=127.0.0.1:1080", "https", ""},
		{"a SOCKS proxy named by its scheme", "socks5://127.0.0.1:1080", "https", ""},
		{"several, the first taken", "first.example:8080;second.example:8080", "https", "http://first.example:8080"},
		{"an empty list", "", "https", ""},
		{"nothing but separators", " ; ;", "https", ""},
	} {
		got := ""
		if proxy := proxyFromList(c.list, c.scheme); proxy != nil {
			got = proxy.String()
		}
		if got != c.want {
			t.Errorf("%s: %q for %s gave %q, want %q", c.name, c.list, c.scheme, got, c.want)
		}
	}
}

func TestAHostOnTheExceptionsListGoesDirect(t *testing.T) {
	for _, c := range []struct {
		host, list string
		want       bool
	}{
		{"api.github.com", "localhost;127.*;10.*;<local>", false},
		{"api.github.com", "*.github.com", true},
		{"API.GitHub.com", "*.github.com", true},
		{"github.com", "*.github.com", false},
		{"github.com", "github.com", true},
		{"10.1.2.3", "localhost;127.*;10.*", true},
		{"fileserver", "<local>", true},
		{"fileserver.example", "<local>", false},
		{"api.github.com", "", false},
		{"api.github.com", "one.example two.example\tapi.github.com", true},
		// Not a pattern at all: passed over, not a failure.
		{"api.github.com", "[", false},
	} {
		if got := bypassed(c.host, c.list); got != c.want {
			t.Errorf("bypassed(%q, %q) = %v, want %v", c.host, c.list, got, c.want)
		}
	}
}

// chooserFor is a chooser on a made-up machine: an environment that names no proxy unless a test
// says so, and the Windows settings and set-up script the test gives it.
func chooserFor(config windowsProxyConfig, script func(target, scriptURL string) (scriptAnswer, error)) *proxyChooser {
	return &proxyChooser{
		log:            slog.New(slog.NewTextHandler(io.Discard, nil)),
		environment:    func(*http.Request) (*url.URL, error) { return nil, nil },
		environmentSet: func() bool { return false },
		config:         func() (windowsProxyConfig, error) { return config, nil },
		script:         script,
		now:            time.Now,
	}
}

func chosen(t *testing.T, c *proxyChooser, target string) string {
	t.Helper()
	request, err := http.NewRequest(http.MethodGet, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	proxy, err := c.choose(request)
	if err != nil {
		t.Fatalf("choose(%s): %v", target, err)
	}
	if proxy == nil {
		return ""
	}
	return proxy.String()
}

func noScript(t *testing.T) func(string, string) (scriptAnswer, error) {
	return func(_, scriptURL string) (scriptAnswer, error) {
		t.Errorf("the set-up script at %q was asked, and none is set", scriptURL)
		return scriptAnswer{}, errors.New("no script")
	}
}

const feedURL = "https://api.github.com/repos/raorbit/dota-recorder/releases/latest"

// What brought this in: a machine that reaches GitHub through the proxy typed into Windows' settings.
func TestTheUpdaterGoesThroughTheProxyWindowsIsSetToUse(t *testing.T) {
	c := chooserFor(windowsProxyConfig{proxies: "127.0.0.1:7890", bypass: "localhost;127.*;<local>"}, noScript(t))

	if got, want := chosen(t, c, feedURL), "http://127.0.0.1:7890"; got != want {
		t.Errorf("the feed goes through %q, want %q", got, want)
	}
}

func TestWithNoProxySetInWindowsRequestsGoDirect(t *testing.T) {
	c := chooserFor(windowsProxyConfig{}, noScript(t))

	if got := chosen(t, c, feedURL); got != "" {
		t.Errorf("the feed goes through %q, want no proxy", got)
	}
}

func TestAHostWindowsExceptsGoesDirect(t *testing.T) {
	c := chooserFor(windowsProxyConfig{proxies: "127.0.0.1:7890", bypass: "*.github.com"}, noScript(t))

	if got := chosen(t, c, feedURL); got != "" {
		t.Errorf("the feed goes through %q, want no proxy for a host on the exceptions list", got)
	}
}

// The tests' own servers, and anything else on this machine, are never sent to a proxy, whatever
// Windows is set to. Go's own reading of the environment leaves them out the same way.
func TestThisMachineIsNeverReachedThroughAProxy(t *testing.T) {
	c := chooserFor(windowsProxyConfig{proxies: "proxy.example:8080", scriptURL: "http://proxy.example/set-up.pac"}, noScript(t))

	for _, target := range []string{"http://127.0.0.1:4466/x", "http://localhost:8080/x", "http://[::1]:8080/x"} {
		if got := chosen(t, c, target); got != "" {
			t.Errorf("%s goes through %q, want no proxy", target, got)
		}
	}
}

func TestTheEnvironmentStillComesFirst(t *testing.T) {
	fromEnvironment, _ := url.Parse("http://from-the-environment.example:3128")
	c := chooserFor(windowsProxyConfig{proxies: "from-windows.example:8080"}, noScript(t))
	c.environment = func(*http.Request) (*url.URL, error) { return fromEnvironment, nil }
	c.environmentSet = func() bool { return true }

	if got, want := chosen(t, c, feedURL), fromEnvironment.String(); got != want {
		t.Errorf("the feed goes through %q, want the environment's %q", got, want)
	}
}

// NO_PROXY in an environment that names a proxy means direct, not "ask Windows instead".
func TestAHostTheEnvironmentSendsDirectStaysDirect(t *testing.T) {
	c := chooserFor(windowsProxyConfig{proxies: "from-windows.example:8080"}, noScript(t))
	c.environmentSet = func() bool { return true }

	if got := chosen(t, c, feedURL); got != "" {
		t.Errorf("the feed goes through %q, want no proxy", got)
	}
}

func TestASetUpScriptDecidesBeforeTheProxyTypedIn(t *testing.T) {
	answers := map[string]scriptAnswer{
		"https://api.github.com/":     {proxies: "from-the-script.example:3128"},
		"https://direct.example/":     {direct: true},
		"https://excepted.example/":   {proxies: "from-the-script.example:3128", bypass: "excepted.example"},
		"https://socks-only.example/": {proxies: "socks=127.0.0.1:1080"},
	}
	c := chooserFor(windowsProxyConfig{scriptURL: "http://127.0.0.1:1080/set-up.pac", proxies: "typed-in.example:8080"},
		func(target, scriptURL string) (scriptAnswer, error) {
			if scriptURL != "http://127.0.0.1:1080/set-up.pac" {
				t.Errorf("asked the script at %q", scriptURL)
			}
			answer, known := answers[target]
			if !known {
				return scriptAnswer{}, errors.New("the script could not be fetched")
			}
			return answer, nil
		})

	for target, want := range map[string]string{
		"https://api.github.com/":     "http://from-the-script.example:3128",
		"https://direct.example/":     "",
		"https://excepted.example/":   "",
		"https://socks-only.example/": "",
	} {
		if got := chosen(t, c, target); got != want {
			t.Errorf("%s goes through %q, want %q", target, got, want)
		}
	}
	// Last, because the script is then left alone for a while: one that can't be had is passed over,
	// and the proxy typed in is what is left.
	if got, want := chosen(t, c, "https://unanswered.example/"), "http://typed-in.example:8080"; got != want {
		t.Errorf("with no answer from the script the request goes through %q, want %q", got, want)
	}
}

// A release's files are downloaded from an address that carries a signature. The set-up script is
// told which server is being reached and nothing more.
func TestASetUpScriptIsToldTheServerAndNothingElse(t *testing.T) {
	var asked []string
	c := chooserFor(windowsProxyConfig{scriptURL: "http://127.0.0.1:1080/set-up.pac"},
		func(target, _ string) (scriptAnswer, error) {
			asked = append(asked, target)
			return scriptAnswer{proxies: "from-the-script.example:3128"}, nil
		})

	got := chosen(t, c, "https://objects.githubusercontent.com/release-asset/1/2?X-Amz-Signature=secret&actor_id=3")

	if got != "http://from-the-script.example:3128" {
		t.Errorf("the download goes through %q, want the script's proxy", got)
	}
	if want := []string{"https://objects.githubusercontent.com/"}; len(asked) != 1 || asked[0] != want[0] {
		t.Errorf("the script was asked about %q, want %q", asked, want)
	}
}

func TestSettingsThatCannotBeReadMeanNoProxy(t *testing.T) {
	c := chooserFor(windowsProxyConfig{}, noScript(t))
	c.config = func() (windowsProxyConfig, error) { return windowsProxyConfig{}, errors.New("no such call") }

	if got := chosen(t, c, feedURL); got != "" {
		t.Errorf("the feed goes through %q, want no proxy", got)
	}
}

// The two calls into Windows, for real. Reading the settings changes nothing, and whatever this
// machine is set to is a fine answer: the call has to come back without an error.
func TestWindowsHandsOverItsProxySettings(t *testing.T) {
	config, err := readWindowsProxyConfig()

	if err != nil {
		t.Fatalf("readWindowsProxyConfig: %v", err)
	}
	if strings.ContainsRune(config.scriptURL+config.proxies+config.bypass, 0) {
		t.Errorf("a setting came back with a NUL in it: %+v", config)
	}
}

// Windows fetches a set-up script from a server of the test's and runs it: one host is sent to a
// proxy, another direct. No setting of the machine's is involved.
func TestWindowsRunsASetUpScript(t *testing.T) {
	const script = `function FindProxyForURL(url, host) {
  if (host == "proxied.example") return "PROXY from-the-script.example:3128";
  return "DIRECT";
}`
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-ns-proxy-autoconfig")
		io.WriteString(w, script)
	}))
	defer server.Close()
	scriptURL := server.URL + "/set-up.pac"

	proxied, err := askProxyScript("https://proxied.example/releases", scriptURL)
	if err != nil {
		// The service that runs these scripts is switched off on some machines, a build runner's
		// among them, and then there is nothing to test here.
		t.Skipf("Windows would not run a set-up script here: %v", err)
	}
	if proxied.direct || proxyFromList(proxied.proxies, "https") == nil ||
		proxyFromList(proxied.proxies, "https").String() != "http://from-the-script.example:3128" {
		t.Errorf("the script's proxied host got %+v, want the proxy from-the-script.example:3128", proxied)
	}

	direct, err := askProxyScript("https://elsewhere.example/releases", scriptURL)
	if err != nil {
		t.Fatalf("the second question: %v", err)
	}
	if !direct.direct {
		t.Errorf("the script's other hosts got %+v, want direct", direct)
	}

	if _, err := askProxyScript("https://proxied.example/releases", "http://127.0.0.1:1/no-such-script.pac"); err == nil {
		t.Error("a script that is not there gave an answer")
	}
}

// A set-up script on a server that can't be reached costs every request the time it takes to give
// up on it. So one that gave no answer is left alone for a while, and the proxy typed in, or none,
// is what requests get meanwhile.
func TestASetUpScriptThatGaveNoAnswerIsNotAskedAgainAtOnce(t *testing.T) {
	asked := map[string]int{}
	now := time.Date(2026, 12, 6, 20, 0, 0, 0, time.UTC)
	config := windowsProxyConfig{scriptURL: "http://unreachable.example/set-up.pac", proxies: "typed-in.example:8080"}
	c := chooserFor(config, func(_, scriptURL string) (scriptAnswer, error) {
		asked[scriptURL]++
		return scriptAnswer{}, errors.New("the script could not be fetched")
	})
	c.config = func() (windowsProxyConfig, error) { return config, nil }
	c.now = func() time.Time { return now }

	for range 3 {
		if got, want := chosen(t, c, feedURL), "http://typed-in.example:8080"; got != want {
			t.Fatalf("the feed goes through %q, want the proxy typed in, %q", got, want)
		}
	}
	if got := asked[config.scriptURL]; got != 1 {
		t.Errorf("the script was asked %d times for three requests, want once", got)
	}

	// Another script is another server, and is asked at once.
	config.scriptURL = "http://another.example/set-up.pac"
	chosen(t, c, feedURL)
	if got := asked[config.scriptURL]; got != 1 {
		t.Errorf("a newly set script was asked %d times, want once", got)
	}

	now = now.Add(scriptRetryAfter + time.Second)
	chosen(t, c, feedURL)
	if got := asked[config.scriptURL]; got != 2 {
		t.Errorf("after the wait the script was asked %d times in all, want 2", got)
	}
}

// With no HTTP client of the caller's, the controller's own sends its requests through the proxy the
// chooser names, and still gives up on a server that never answers. The proxy here is a server of
// the test's, which sees the request for a host that doesn't exist.
func TestTheControllersOwnClientGoesThroughTheProxyTheChooserNames(t *testing.T) {
	through := make(chan string, 1)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		through <- r.URL.String()
		io.WriteString(w, "answered by the proxy")
	}))
	defer proxy.Close()
	chooser := chooserFor(windowsProxyConfig{proxies: strings.TrimPrefix(proxy.URL, "http://")}, noScript(t))

	client := defaultClient(chooser)

	response, err := client.Get("http://feed.invalid/releases/latest")
	if err != nil {
		t.Fatalf("the request: %v", err)
	}
	defer response.Body.Close()
	body, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != "answered by the proxy" {
		t.Errorf("the answer is %q, want the proxy's", body)
	}
	select {
	case got := <-through:
		if got != "http://feed.invalid/releases/latest" {
			t.Errorf("the proxy was asked for %q", got)
		}
	default:
		t.Error("the request did not go through the proxy")
	}
	if transport := client.Transport.(*http.Transport); transport.ResponseHeaderTimeout != responseHeaderTimeout {
		t.Errorf("it waits %v for a server's answer, want %v", transport.ResponseHeaderTimeout, responseHeaderTimeout)
	}
}
