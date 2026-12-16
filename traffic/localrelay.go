package traffic

import (
	"bytes"
	"fmt"
	"io"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"
)

const (
	relayHeadLimit   = 64 << 10
	relayHeadTimeout = 5 * time.Second
	relayDialTimeout = 5 * time.Second
)

// LocalContextRelay is a loopback TCP forwarder that stamps the first request
// head of every connection with the Proxy-Authorization attribution tag before
// handing the connection to the recording proxy. Chromium rejects credentials
// inline in --proxy-server, so a host-side browser would otherwise look like
// any other 127.0.0.1 client and lose its task attribution.
//
// One stamp per connection is enough: the proxy records the parsed tag against
// the connection address and reuses it for later requests on that connection.
type LocalContextRelay struct {
	ln       net.Listener
	target   string
	authLine string
	once     sync.Once
}

// NewLocalContextRelay listens on a random loopback port and forwards to the
// recording proxy at targetURL (http://127.0.0.1:<port>). It returns (nil, nil)
// when id carries no attribution fields, so callers can skip relaying without
// special-casing the empty identity.
func NewLocalContextRelay(targetURL string, id SourceIdentity) (*LocalContextRelay, error) {
	header := ProxyAuthorizationHeader(id)
	if header == "" {
		return nil, nil
	}
	u, err := url.Parse(strings.TrimSpace(targetURL))
	if err != nil {
		return nil, fmt.Errorf("relay target %q: %w", targetURL, err)
	}
	if u.Scheme != "http" || u.Host == "" {
		return nil, fmt.Errorf("relay target %q must be an http proxy URL", targetURL)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	r := &LocalContextRelay{
		ln:       ln,
		target:   u.Host,
		authLine: "Proxy-Authorization: " + header + "\r\n",
	}
	go r.serve()
	return r, nil
}

// Addr is the loopback host:port browsers should use as their proxy.
func (r *LocalContextRelay) Addr() string { return r.ln.Addr().String() }

// URL is the --proxy-server value pointing browsers at this relay.
func (r *LocalContextRelay) URL() string { return "http://" + r.Addr() }

// Close stops accepting new connections; established tunnels finish on their
// own when the browser closes them.
func (r *LocalContextRelay) Close() error {
	var err error
	r.once.Do(func() { err = r.ln.Close() })
	return err
}

func (r *LocalContextRelay) serve() {
	for {
		conn, err := r.ln.Accept()
		if err != nil {
			return
		}
		go r.handle(conn)
	}
}

func (r *LocalContextRelay) handle(client net.Conn) {
	defer client.Close()
	upstream, err := net.DialTimeout("tcp", r.target, relayDialTimeout)
	if err != nil {
		return
	}
	defer upstream.Close()

	head, rest, err := readRequestHead(client)
	if err != nil {
		return
	}
	if _, err := upstream.Write(injectProxyAuthorization(head, r.authLine)); err != nil {
		return
	}
	if len(rest) > 0 {
		if _, err := upstream.Write(rest); err != nil {
			return
		}
	}
	go func() {
		_, _ = io.Copy(upstream, client)
		if tcp, ok := upstream.(*net.TCPConn); ok {
			_ = tcp.CloseWrite()
		}
	}()
	_, _ = io.Copy(client, upstream)
}

func readRequestHead(conn net.Conn) (head, rest []byte, err error) {
	_ = conn.SetReadDeadline(time.Now().Add(relayHeadTimeout))
	buf := make([]byte, 0, 4096)
	tmp := make([]byte, 4096)
	for {
		n, readErr := conn.Read(tmp)
		if n > 0 {
			buf = append(buf, tmp[:n]...)
			if i := bytes.Index(buf, []byte("\r\n\r\n")); i >= 0 {
				end := i + 4
				_ = conn.SetReadDeadline(time.Time{})
				return buf[:end], buf[end:], nil
			}
			if len(buf) > relayHeadLimit {
				return nil, nil, fmt.Errorf("request head exceeds %d bytes", relayHeadLimit)
			}
		}
		if readErr != nil {
			return nil, nil, readErr
		}
	}
}

// injectProxyAuthorization appends authLine before the head terminator unless
// the client already sent its own Proxy-Authorization, which is preserved
// verbatim.
func injectProxyAuthorization(head []byte, authLine string) []byte {
	if authLine == "" || hasProxyAuthorization(head) || !bytes.HasSuffix(head, []byte("\r\n\r\n")) {
		return head
	}
	out := make([]byte, 0, len(head)+len(authLine))
	out = append(out, head[:len(head)-2]...)
	out = append(out, authLine...)
	out = append(out, "\r\n"...)
	return out
}

func hasProxyAuthorization(head []byte) bool {
	lines := bytes.Split(head, []byte("\r\n"))
	for _, line := range lines[1:] {
		if len(line) == 0 {
			return false
		}
		name, _, ok := bytes.Cut(line, []byte(":"))
		if ok && strings.EqualFold(string(bytes.TrimSpace(name)), "Proxy-Authorization") {
			return true
		}
	}
	return false
}
