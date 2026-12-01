package update

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode"
	"unsafe"

	"golang.org/x/sys/windows"
)

// The proxy the updater's requests go through.
//
// 0.1.x's updater ran on Chromium's network stack, which uses the proxy Windows is set to use
// (Settings > Network > Proxy). Go reads only HTTP_PROXY and its kin from the environment, so on a
// machine that reaches GitHub through that proxy, a local proxy tool's say, the install that 0.1.x
// updated into this app could never update itself again. So the updater asks Windows too.
//
// The environment still comes first, as it always has. Without it: the set-up script (PAC) when one
// is named, then the proxy that is typed in with its exceptions. "Automatically detect settings" is
// not followed: it is on by default, finds nothing on a home network, and looking takes seconds on
// every connection. A proxy that wants a password is not answered. Recordings are looked up at
// OpenDota without any of this, as in 0.1.x, whose core never used the system's proxy either.

// windowsProxyConfig is what Windows holds for the signed-in user.
type windowsProxyConfig struct {
	// scriptURL is the address of a set-up script (PAC), blank for none.
	scriptURL string
	// proxies is the proxy typed in, as WinHTTP lists them: "host:port", or one per protocol as in
	// "http=one:80;https=two:443". Blank for none.
	proxies string
	// bypass is the list of hosts that proxy is not used for.
	bypass string
}

// scriptAnswer is what a set-up script said for one address.
type scriptAnswer struct {
	// direct is the script saying to use no proxy.
	direct  bool
	proxies string
	bypass  string
}

// scriptRetryAfter is how long a set-up script that gave no answer is left alone. Asking takes as
// long as its server takes to be given up on, ten seconds and more for one that is out of reach (a
// laptop away from the network its script is on), and every request asks: the check, the redirects
// and each file of a download.
const scriptRetryAfter = 5 * time.Minute

// proxyChooser picks the proxy for a request. The two lookups and the clock are seams for tests.
type proxyChooser struct {
	log         *slog.Logger
	environment func(*http.Request) (*url.URL, error)
	// environmentSet reports whether the environment names a proxy at all. When it does, a request
	// it sends direct (NO_PROXY) stays direct.
	environmentSet func() bool
	config         func() (windowsProxyConfig, error)
	script         func(target, scriptURL string) (scriptAnswer, error)
	now            func() time.Time

	mu       sync.Mutex
	lastSaid string
	// failedScript is the set-up script that last gave no answer, and failedAt when.
	failedScript string
	failedAt     time.Time
}

func newProxyChooser(logger *slog.Logger) *proxyChooser {
	return &proxyChooser{
		log:         logger,
		environment: http.ProxyFromEnvironment,
		environmentSet: func() bool {
			for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY"} {
				if os.Getenv(name) != "" {
					return true
				}
			}
			return false
		},
		config: readWindowsProxyConfig,
		script: askProxyScript,
		now:    time.Now,
	}
}

// givenUpOn reports whether the script at scriptURL gave no answer a moment ago, so that it isn't
// asked again yet.
func (c *proxyChooser) givenUpOn(scriptURL string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.failedScript == scriptURL && c.now().Sub(c.failedAt) < scriptRetryAfter
}

func (c *proxyChooser) giveUpOn(scriptURL string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failedScript, c.failedAt = scriptURL, c.now()
}

// choose is an http.Transport's Proxy. It never fails a request over a lookup that went wrong: the
// request then goes direct, as every request did before.
func (c *proxyChooser) choose(request *http.Request) (*url.URL, error) {
	if proxy, err := c.environment(request); proxy != nil || err != nil {
		return proxy, err
	}
	if c.environmentSet() {
		return nil, nil
	}
	proxy := c.fromWindows(request.URL)
	c.say(proxy)
	return proxy, nil
}

func (c *proxyChooser) fromWindows(target *url.URL) *url.URL {
	host := target.Hostname()
	if isLoopback(host) {
		return nil
	}
	config, err := c.config()
	if err != nil {
		c.log.Debug("update: could not read the proxy Windows is set to use", "err", err)
		return nil
	}
	if config.scriptURL != "" && !c.givenUpOn(config.scriptURL) {
		// The script is asked about the server alone, as browsers ask it. A download's address can
		// carry a signature that lets whoever holds it fetch the file, and a script has no need of it.
		asked := url.URL{Scheme: target.Scheme, Host: target.Host, Path: "/"}
		answer, err := c.script(asked.String(), config.scriptURL)
		switch {
		case err != nil:
			// A script that can't be fetched is passed over, as browsers pass it over, and not asked
			// again for a while.
			c.giveUpOn(config.scriptURL)
			c.log.Debug("update: the proxy set-up script gave no answer", "err", err)
		case answer.direct || bypassed(host, answer.bypass):
			return nil
		default:
			return proxyFromList(answer.proxies, target.Scheme)
		}
	}
	if config.proxies == "" || bypassed(host, config.bypass) {
		return nil
	}
	return proxyFromList(config.proxies, target.Scheme)
}

// say logs the proxy in use when it is another than the last one logged, so the log shows where the
// updater's requests went.
func (c *proxyChooser) say(proxy *url.URL) {
	if proxy == nil {
		return
	}
	c.mu.Lock()
	changed := proxy.Host != c.lastSaid
	c.lastSaid = proxy.Host
	c.mu.Unlock()
	if changed {
		c.log.Info("update: going through the proxy Windows is set to use", "proxy", proxy.Host)
	}
}

func isLoopback(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func listSeparator(r rune) bool { return r == ';' || unicode.IsSpace(r) }

// proxyFromList picks the proxy for a scheme out of a list as WinHTTP writes one: entries with ; or
// spaces between them, each "host:port" for every protocol or "<protocol>=host:port" for one. An
// entry for the scheme wins over one for every protocol, and with neither there is no proxy, which
// is how Windows reads the list too. Only a proxy spoken to over HTTP or HTTPS is taken: a SOCKS
// entry ("socks=") is passed over.
func proxyFromList(list, scheme string) *url.URL {
	var forAll, forScheme string
	for _, entry := range strings.FieldsFunc(list, listSeparator) {
		protocol, server, named := strings.Cut(entry, "=")
		switch {
		case !named:
			if forAll == "" {
				forAll = entry
			}
		case strings.EqualFold(protocol, scheme) && forScheme == "":
			forScheme = server
		}
	}
	server := forScheme
	if server == "" {
		server = forAll
	}
	if server == "" {
		return nil
	}
	if !strings.Contains(server, "://") {
		server = "http://" + server
	}
	proxy, err := url.Parse(server)
	if err != nil || proxy.Host == "" || (proxy.Scheme != "http" && proxy.Scheme != "https") {
		return nil
	}
	return proxy
}

// bypassed reports whether host is on a list of exceptions as Windows keeps one: host names with ;
// or spaces between them, * standing for any run of characters, and <local> for every name without
// a dot in it.
func bypassed(host, list string) bool {
	host = strings.ToLower(host)
	for _, pattern := range strings.FieldsFunc(strings.ToLower(list), listSeparator) {
		if pattern == "<local>" {
			if !strings.Contains(host, ".") {
				return true
			}
			continue
		}
		if matched, err := path.Match(pattern, host); err == nil && matched {
			return true
		}
	}
	return false
}

var (
	winhttp                                   = windows.NewLazySystemDLL("winhttp.dll")
	procWinHTTPGetIEProxyConfigForCurrentUser = winhttp.NewProc("WinHttpGetIEProxyConfigForCurrentUser")
	procWinHTTPOpen                           = winhttp.NewProc("WinHttpOpen")
	procWinHTTPSetTimeouts                    = winhttp.NewProc("WinHttpSetTimeouts")
	procWinHTTPGetProxyForURL                 = winhttp.NewProc("WinHttpGetProxyForUrl")
	procGlobalFree                            = windows.NewLazySystemDLL("kernel32.dll").NewProc("GlobalFree")
)

// WINHTTP_CURRENT_USER_IE_PROXY_CONFIG.
type winhttpUserProxyConfig struct {
	autoDetect    int32
	autoConfigURL *uint16
	proxy         *uint16
	proxyBypass   *uint16
}

// WINHTTP_AUTOPROXY_OPTIONS.
type winhttpAutoProxyOptions struct {
	flags                 uint32
	autoDetectFlags       uint32
	autoConfigURL         *uint16
	reserved              uintptr
	reservedToo           uint32
	autoLogonIfChallenged int32
}

// WINHTTP_PROXY_INFO.
type winhttpProxyInfo struct {
	accessType  uint32
	proxy       *uint16
	proxyBypass *uint16
}

const (
	winhttpAccessTypeNoProxy    = 1
	winhttpAccessTypeNamedProxy = 3
	winhttpAutoProxyConfigURL   = 0x2

	// proxyScriptTimeoutMs bounds each step of fetching a set-up script: finding its server,
	// connecting, asking and being answered. WinHTTP's own limits run to a minute.
	proxyScriptTimeoutMs = 10_000
)

// takeString reads a string WinHTTP allocated and frees it.
func takeString(text *uint16) string {
	if text == nil {
		return ""
	}
	defer procGlobalFree.Call(uintptr(unsafe.Pointer(text)))
	return windows.UTF16PtrToString(text)
}

// readWindowsProxyConfig reads the proxy settings of the signed-in user, the ones Settings shows.
func readWindowsProxyConfig() (windowsProxyConfig, error) {
	if err := procWinHTTPGetIEProxyConfigForCurrentUser.Find(); err != nil {
		return windowsProxyConfig{}, err
	}
	var raw winhttpUserProxyConfig
	ok, _, callErr := procWinHTTPGetIEProxyConfigForCurrentUser.Call(uintptr(unsafe.Pointer(&raw)))
	if ok == 0 {
		return windowsProxyConfig{}, fmt.Errorf("WinHttpGetIEProxyConfigForCurrentUser: %w", callErr)
	}
	return windowsProxyConfig{
		scriptURL: strings.TrimSpace(takeString(raw.autoConfigURL)),
		proxies:   strings.TrimSpace(takeString(raw.proxy)),
		bypass:    takeString(raw.proxyBypass),
	}, nil
}

// proxySession is the one WinHTTP session set-up scripts are run in. WinHTTP keeps a fetched script
// with the session, so it is opened once and kept for as long as the app runs.
var proxySession = sync.OnceValues(func() (uintptr, error) {
	for _, proc := range []*windows.LazyProc{procWinHTTPOpen, procWinHTTPSetTimeouts, procWinHTTPGetProxyForURL} {
		if err := proc.Find(); err != nil {
			return 0, err
		}
	}
	agent, err := windows.UTF16PtrFromString("dotarec")
	if err != nil {
		return 0, err
	}
	session, _, callErr := procWinHTTPOpen.Call(uintptr(unsafe.Pointer(agent)), winhttpAccessTypeNoProxy, 0, 0, 0)
	if session == 0 {
		return 0, fmt.Errorf("WinHttpOpen: %w", callErr)
	}
	// Best effort: without it a script on a server that never answers holds a request up for longer.
	procWinHTTPSetTimeouts.Call(session, proxyScriptTimeoutMs, proxyScriptTimeoutMs, proxyScriptTimeoutMs, proxyScriptTimeoutMs)
	return session, nil
})

// askProxyScript has Windows fetch the set-up script at scriptURL and run it for target. Windows
// runs the script, in its own service where it has one, so nothing of it runs in this process. No
// sign-in is offered to a server that asks for one before it hands the script out.
func askProxyScript(target, scriptURL string) (scriptAnswer, error) {
	session, err := proxySession()
	if err != nil {
		return scriptAnswer{}, err
	}
	targetPtr, err := windows.UTF16PtrFromString(target)
	if err != nil {
		return scriptAnswer{}, err
	}
	scriptPtr, err := windows.UTF16PtrFromString(scriptURL)
	if err != nil {
		return scriptAnswer{}, err
	}
	options := winhttpAutoProxyOptions{flags: winhttpAutoProxyConfigURL, autoConfigURL: scriptPtr}
	var info winhttpProxyInfo
	ok, _, callErr := procWinHTTPGetProxyForURL.Call(session, uintptr(unsafe.Pointer(targetPtr)),
		uintptr(unsafe.Pointer(&options)), uintptr(unsafe.Pointer(&info)))
	runtime.KeepAlive(scriptPtr)
	if ok == 0 {
		return scriptAnswer{}, fmt.Errorf("WinHttpGetProxyForUrl: %w", callErr)
	}
	answer := scriptAnswer{proxies: takeString(info.proxy), bypass: takeString(info.proxyBypass)}
	switch info.accessType {
	case winhttpAccessTypeNoProxy:
		answer.direct = true
	case winhttpAccessTypeNamedProxy:
	default:
		return scriptAnswer{}, errors.New("WinHttpGetProxyForUrl: an access type that is neither direct nor a named proxy")
	}
	return answer, nil
}
