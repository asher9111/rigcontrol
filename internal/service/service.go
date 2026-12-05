// Package service wires the packages into a running node: the peer API
// listener (mutual TLS, LAN-only), the local control API, discovery, the job
// manager and the audit log.
package service

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"rigcontrol/internal/audit"
	"rigcontrol/internal/config"
	"rigcontrol/internal/desktop"
	"rigcontrol/internal/discovery"
	"rigcontrol/internal/jobs"
	"rigcontrol/internal/localapi"
	"rigcontrol/internal/netguard"
	"rigcontrol/internal/pairing"
	"rigcontrol/internal/peerapi"
	"rigcontrol/internal/peers"
	"rigcontrol/internal/power"
	"rigcontrol/internal/rpath"
	"rigcontrol/internal/runners"
	"rigcontrol/internal/session"
	"rigcontrol/internal/sysinfo"
	"rigcontrol/internal/transfer"
	"rigcontrol/internal/trust"
	"rigcontrol/internal/update"
	"rigcontrol/internal/winsvc"
)

const (
	auditMaxBytes = 10 << 20
	auditKeep     = 5
	pruneEvery    = time.Hour
	queryWait     = time.Second      // active discovery for `machines`
	discoRetry    = 30 * time.Second // after discovery stops on its own
	stopGrace     = 2 * time.Second  // open peer requests at Stop
)

// logf reports background problems (stderr).
var logf = log.Printf

// Service is a running node.
type Service struct {
	cfg      config.Config
	name     string
	addr     string // peer API listen address
	port     int
	selfDial string // address this node dials itself on
	extra    []*net.IPNet

	trust  *trust.State
	peers  *peers.Registry
	audit  *audit.Log
	server *peerapi.Server
	pool   *localapi.Pool
	jobs   *jobs.Manager
	api    *localapi.API
	http   *http.Server

	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	trustCh chan struct{} // group CA changed: restart discovery

	stopOnce sync.Once
	stopErr  error
}

// deps are the node's replaceable collaborators (tests inject fakes).
type deps struct {
	system   sysinfo.System
	desktop  desktop.Desktop
	live     desktop.Live
	launcher session.Launcher
	power    power.Power
	sas      func() error    // nil: Ctrl+Alt+Del answers not_service
	updater  peerapi.Updater // nil: the real one, built in Start
	exeSHA   func() string   // nil: update.OwnSHA
	firewall func() bool     // nil: /local/self does not report the firewall
}

// Option customises Start.
type Option func(*deps)

// WithSystem replaces the host-inspection backend (default sysinfo.New()).
func WithSystem(s sysinfo.System) Option { return func(d *deps) { d.system = s } }

// WithDesktop replaces the desktop backend (default desktop.NewLocal()).
func WithDesktop(dk desktop.Desktop) Option { return func(d *deps) { d.desktop = dk } }

// WithLive replaces the live screen, input and clipboard backend (default
// desktop.NewLocal()); nil turns those routes off (503).
func WithLive(l desktop.Live) Option { return func(d *deps) { d.live = l } }

// WithLauncher sets how programs are started as the logged-in user (service
// mode). Without it exec and start run as the node's own account.
func WithLauncher(l session.Launcher) Option { return func(d *deps) { d.launcher = l } }

// WithPower replaces the reboot/shutdown/logoff backend (default power.New()).
// Tests must always inject a fake.
func WithPower(p power.Power) Option { return func(d *deps) { d.power = p } }

// WithSAS sets what sends Ctrl+Alt+Del (service mode: sas.Send). Without it
// POST /v1/sas answers not_service.
func WithSAS(f func() error) Option { return func(d *deps) { d.sas = f } }

// WithUpdater replaces what stages pushed updates (default: an
// update.Stager on this exe's folder, which refuses unless the node runs as
// the installed service). Tests inject a fake.
func WithUpdater(u peerapi.Updater) Option { return func(d *deps) { d.updater = u } }

// WithExeSHA replaces the running exe's SHA-256 that the node reports
// (GET /v1/version, /local/self). Tests use it to fake an update's outcome.
func WithExeSHA(f func() string) Option { return func(d *deps) { d.exeSHA = f } }

// WithFirewallCheck sets what reports whether this PC's firewall rules for
// RigControl are in place (service mode: firewall.Present), for /local/self.
func WithFirewallCheck(f func() bool) Option { return func(d *deps) { d.firewall = f } }

// newDeps applies options over the foreground defaults: sysinfo.New(),
// desktop.NewLocal() (also the Live) and no Launcher.
func newDeps(options []Option) deps {
	local := desktop.NewLocal()
	d := deps{system: sysinfo.New(), desktop: local, live: local, power: power.New()}
	for _, o := range options {
		o(&d)
	}
	return d
}

// buildRunners is the job manager's runner table.
func buildRunners(d deps, machine string, dial func(machine, fp string) (transfer.Source, func(), error)) map[string]jobs.Runner {
	return map[string]jobs.Runner{
		jobs.KindPull: &runners.PullRunner{Dial: dial},
		jobs.KindExec: runners.ExecRunner{Launcher: d.launcher, Machine: machine, Logf: logf},
	}
}

// Start brings a node up. It fails without side effects on the network when
// the control pipe, the peer port or the discovery port is already in use.
// ctx bounds background work; call Stop to shut the node down.
func Start(ctx context.Context, cfg config.Config, options ...Option) (svc *Service, err error) {
	d := newDeps(options)
	if cfg.DataDir == "" {
		return nil, errors.New("service: no data directory")
	}
	extra, err := parseCIDRs(cfg.AllowCIDRs)
	if err != nil {
		return nil, err
	}
	s := &Service{cfg: cfg, name: rpath.Sanitize(cfg.Name), extra: extra, trustCh: make(chan struct{}, 1)}

	var undo []func()
	defer func() {
		if err != nil {
			for i := len(undo) - 1; i >= 0; i-- {
				undo[i]()
			}
		}
	}()

	// Claim the endpoints first, so a second node fails before touching state.
	localLn, err := localapi.Listen(cfg)
	if err != nil {
		return nil, err
	}
	undo = append(undo, func() { localLn.Close() })
	peerLn, err := net.Listen("tcp", net.JoinHostPort(cfg.ListenHost, strconv.Itoa(cfg.Port)))
	if err != nil {
		return nil, portError("peer API", "TCP", cfg.Port, err)
	}
	undo = append(undo, func() { peerLn.Close() })
	s.addr = peerLn.Addr().String()
	s.port = peerLn.Addr().(*net.TCPAddr).Port
	s.selfDial = net.JoinHostPort(selfHost(cfg.ListenHost), strconv.Itoa(s.port))
	if cfg.DiscoveryPort != 0 {
		// discovery.Run binds later (and again after a group change); check now.
		c, err := net.ListenPacket("udp4", ":"+strconv.Itoa(cfg.DiscoveryPort))
		if err != nil {
			return nil, portError("discovery", "UDP", cfg.DiscoveryPort, err)
		}
		c.Close()
	}

	if s.trust, err = trust.Load(cfg.DataDir, s.name); err != nil {
		return nil, fmt.Errorf("service: trust state: %w", err)
	}
	if s.peers, err = peers.Load(cfg.DataDir); err != nil {
		return nil, fmt.Errorf("service: peers: %w", err)
	}
	if s.audit, err = audit.Open(filepath.Join(cfg.DataDir, "audit.log"), auditMaxBytes, auditKeep); err != nil {
		return nil, fmt.Errorf("service: audit log: %w", err)
	}
	undo = append(undo, func() { s.audit.Close() })

	s.server = peerapi.NewServer(s.trust, peerapi.Info{Name: s.name, Fingerprint: s.trust.Fingerprint()})
	s.server.Transfer = cfg.Transfer
	s.server.Audit = s.audit
	s.server.Pairing = pairing.NewWindow(time.Now)
	s.server.Peers = s.peers
	s.server.SourceAllowed = func(ip net.IP) bool { return netguard.Allowed(ip, extra) }
	s.server.System = d.system
	s.server.Desktop = d.desktop
	s.server.Live = d.live
	s.server.Launcher = d.launcher
	s.server.Power = d.power
	s.server.SAS = d.sas
	s.server.Update = d.updater
	if s.server.Update == nil {
		s.server.Update = update.New(update.Options{DataDir: cfg.DataDir, Service: winsvc.ServiceName, IsService: winsvc.IsService})
	}
	s.server.ExeSHA = d.exeSHA
	s.server.Logf = logf
	s.pool = localapi.NewPool(s.trust)
	undo = append(undo, s.pool.Close)

	s.jobs, err = jobs.NewManager(filepath.Join(cfg.DataDir, "jobs"), s.name, buildRunners(d, s.name, s.dial), nil)
	if err != nil {
		return nil, fmt.Errorf("service: jobs: %w", err)
	}
	undo = append(undo, s.jobs.Close)
	s.server.Jobs = s.jobs

	s.ctx, s.cancel = context.WithCancel(ctx)
	undo = append(undo, s.cancel)

	opts := localapi.Options{
		Name: s.name, Trust: s.trust, Peers: s.peers, Server: s.server, Pool: s.pool,
		Audit: s.audit, Addr: s.addr, Addrs: s.lanAddrs, DefaultPort: defaultPort(cfg.Port),
		FirewallOK:    d.firewall,
		OnTrustChange: s.trustChanged,
	}
	if cfg.DiscoveryPort != 0 {
		opts.Query = s.query
	}
	s.api = localapi.New(opts)
	s.server.OnPaired = s.api.OnPaired
	s.server.CAHolderName = s.api.CAHolderName
	s.server.OnGroupCreated = s.api.GroupChanged

	s.http = newPeerHTTPServer(s.server.Mux, peerapi.ServerTLSConfig(s.trust))
	guarded := netguard.WrapListener(peerLn, extra)
	s.wg.Add(2)
	go func() {
		defer s.wg.Done()
		if err := s.http.ServeTLS(guarded, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logf("rc: peer API stopped: %v", err)
		}
	}()
	go func() {
		defer s.wg.Done()
		if err := s.api.Serve(localLn); err != nil {
			logf("rc: control API stopped: %v", err)
		}
	}()

	if err := s.jobs.Resume(); err != nil {
		logf("rc: resuming jobs: %v", err)
	}
	s.wg.Add(1)
	go s.pruneLoop()
	if cfg.DiscoveryPort != 0 {
		s.wg.Add(1)
		go s.discoveryLoop()
	}
	return s, nil
}

// Addr is the peer API listen address (host:port).
func (s *Service) Addr() string { return s.addr }

// Name is this node's machine name.
func (s *Service) Name() string { return s.name }

// Trust is this node's trust state.
func (s *Service) Trust() *trust.State { return s.trust }

// Peers is this node's registry of known machines.
func (s *Service) Peers() *peers.Registry { return s.peers }

// Stop shuts the node down: discovery and background work, the job manager
// (running jobs stay "running" on disk and resume on the next Start), both
// APIs (open requests get a short grace period), peer clients and the audit
// log. It returns within a few seconds and is safe to call twice.
func (s *Service) Stop() error {
	s.stopOnce.Do(func() {
		s.cancel()
		s.server.EndStreams() // waiting join requests are told before the listener goes
		s.jobs.Close()
		var wg sync.WaitGroup
		wg.Add(2)
		go func() { defer wg.Done(); s.api.Close() }()
		go func() {
			defer wg.Done()
			ctx, cancel := context.WithTimeout(context.Background(), stopGrace)
			defer cancel()
			if err := s.http.Shutdown(ctx); err != nil {
				s.http.Close()
			}
		}()
		wg.Wait()
		s.wg.Wait()
		s.pool.Close()
		s.stopErr = s.audit.Close()
	})
	return s.stopErr
}

func (s *Service) isSelf(machine string) bool {
	if strings.EqualFold(machine, s.name) {
		return true
	}
	cn := s.trust.Identity().Cert.Subject.CommonName
	return cn != "" && strings.EqualFold(machine, cn)
}

// dial is PullRunner.Dial: it resolves the machine through the registry (this
// node itself over loopback) to a pooled client pinned to the machine's
// fingerprint. A fingerprint, when given, decides which machine is meant
// (the name may be an alias only the submitting PC knows). It does no
// network I/O; the Puller owns retries.
func (s *Service) dial(machine, fp string) (transfer.Source, func(), error) {
	if fp == s.trust.Fingerprint() || (fp == "" && (machine == "" || s.isSelf(machine))) {
		c, err := s.pool.Client(s.trust.Fingerprint(), s.selfDial)
		return c, nil, err
	}
	var p peers.Peer
	if fp != "" {
		var ok bool
		if p, ok = s.peers.ByFingerprint(fp); !ok {
			return nil, nil, fmt.Errorf("%w: %s (no machine with fingerprint %s is known here; run rc machines or rc add on %s)", peers.ErrUnknownMachine, machine, fp, s.name)
		}
	} else {
		var err error
		if p, err = s.peers.Resolve(machine); err != nil {
			return nil, nil, err
		}
	}
	if p.Addr == "" || p.Fingerprint == "" {
		return nil, nil, fmt.Errorf("no known address for %s (use rc add <ip>)", p.Name)
	}
	c, err := s.pool.Client(p.Fingerprint, p.Addr)
	return c, nil, err
}

func (s *Service) pruneLoop() {
	defer s.wg.Done()
	s.jobs.Prune()
	t := time.NewTicker(pruneEvery)
	defer t.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case <-t.C:
			s.jobs.Prune()
		}
	}
}

func (s *Service) trustChanged() {
	select {
	case s.trustCh <- struct{}{}:
	default:
	}
}

// discoveryLoop runs discovery, restarting it with the new CA whenever the
// group changes. A node in no group runs it too: it announces itself so a
// group's main PC can be asked to let it in, and lists the PCs it hears
// (spec 7.2).
func (s *Service) discoveryLoop() {
	defer s.wg.Done()
	for {
		runCtx, cancel := context.WithCancel(s.ctx)
		done := make(chan error, 1)
		o := s.discoveryOptions()
		go func() { done <- discovery.Run(runCtx, o) }()
		select {
		case <-s.ctx.Done():
			cancel()
			<-done
			return
		case <-s.trustCh:
			cancel()
			<-done
		case err := <-done:
			cancel()
			if err != nil {
				logf("rc: discovery stopped: %v (retrying in %s)", err, discoRetry)
			}
			select {
			case <-s.ctx.Done():
				return
			case <-s.trustCh:
			case <-time.After(discoRetry):
			}
		}
	}
}

func (s *Service) discoveryOptions() discovery.Options {
	return discovery.Options{
		Port:   s.cfg.DiscoveryPort,
		Self:   s.beacon,
		Key:    s.trust.Identity().Key,
		CACert: s.trust.CACert(),
		Revoked: func() map[string]bool {
			m := map[string]bool{}
			for _, f := range s.trust.Revocations().Fingerprints {
				m[f] = true
			}
			return m
		},
		Allow:    func(ip net.IP) bool { return netguard.Allowed(ip, s.extra) },
		OnBeacon: s.api.OnBeacon,
		Extra:    s.groupInfo,
	}
}

// beacon is discovery's Self: it reads only the (locked) trust state and
// immutable fields, so it is safe from any goroutine. It keeps the field set
// older nodes verify; Group and CA go only into query replies (Extra).
func (s *Service) beacon() discovery.Packet {
	id := s.trust.Identity()
	return discovery.Sign(discovery.Beacon{
		Kind:        discovery.KindAnnounce,
		Name:        id.Cert.Subject.CommonName,
		Fingerprint: s.trust.Fingerprint(),
		Version:     peerapi.Version,
		Port:        s.port,
		Time:        time.Now(),
		Cert:        id.Cert.Raw,
	}, id.Key)
}

// groupInfo is what discovery replies tell queriers about this node's group.
func (s *Service) groupInfo() discovery.GroupInfo {
	g := discovery.GroupInfo{Group: s.trust.GroupFingerprint(), CA: s.trust.IsCAHolder()}
	if ca := s.trust.CACert(); ca != nil {
		g.CACert = ca.Raw
	}
	return g
}

// QueryPacket is the discovery query this node sends, and Answer the reply
// it sends to a query: with Observe they let tests (discovery is off there)
// run the real query path between nodes without UDP.
func (s *Service) QueryPacket() discovery.Packet { return s.discoveryOptions().NewQuery("") }

// Answer is this node's discovery reply to query q.
func (s *Service) Answer(q discovery.Packet) (discovery.Packet, error) {
	return s.discoveryOptions().Answer(q)
}

// Observe handles a discovery packet received from from exactly as the
// running discovery does: it is verified against this node's group, its own
// announcements and disallowed sources are ignored, and the rest is recorded.
func (s *Service) Observe(p discovery.Packet, from net.IP) error {
	o := s.discoveryOptions()
	if !o.Allow(from) {
		return errors.New("service: discovery packet from a disallowed address")
	}
	b, err := discovery.Verify(p, o.CACert, o.Revoked(), time.Now())
	if err != nil && !errors.Is(err, discovery.ErrNotMember) {
		return err
	}
	if b.Fingerprint != s.trust.Fingerprint() {
		o.OnBeacon(b, from, err == nil)
	}
	return nil
}

// query is the local API's active discovery for /local/machines and
// /local/nearby.
func (s *Service) query(ctx context.Context) []discovery.Found {
	found, err := discovery.Query(ctx, s.discoveryOptions(), queryWait)
	if err != nil {
		return nil
	}
	return found
}

// newPeerHTTPServer is the peer API's HTTP server. Idle connections and slow
// request headers are reaped; there is deliberately no ReadTimeout or
// WriteTimeout, which would cut off long transfers and follow streams (an
// open HTTP/2 stream keeps its connection from being idle). Instead, an
// HTTP/2 connection that has been silent for 15 s is pinged and closed when
// no answer comes within 10 s: a viewer whose link dropped (Wi-Fi off) is
// noticed within ~25 s, which ends its live input stream so the rig
// releases every key and button still held.
func newPeerHTTPServer(h http.Handler, tlsCfg *tls.Config) *http.Server {
	return &http.Server{
		Handler:           h,
		TLSConfig:         tlsCfg,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       120 * time.Second,
		HTTP2:             &http.HTTP2Config{SendPingTimeout: 15 * time.Second, PingTimeout: 10 * time.Second},
		ErrorLog:          log.New(io.Discard, "", 0), // rejected handshakes are expected
	}
}

func parseCIDRs(cs []string) ([]*net.IPNet, error) {
	var out []*net.IPNet
	for _, c := range cs {
		_, n, err := net.ParseCIDR(strings.TrimSpace(c))
		if err != nil {
			return nil, fmt.Errorf("service: allow_cidrs: %w", err)
		}
		out = append(out, n)
	}
	return out, nil
}

// lanAddrs is where other PCs reach this node: its listen address when it
// listens on one, else the LAN addresses of this PC's interfaces (looked up
// on each call, so a new DHCP lease shows).
func (s *Service) lanAddrs() []string {
	return reachableAddrs(s.cfg.ListenHost, s.addr, func() []string { return netguard.LANAddrs(s.port, s.extra) })
}

// reachableAddrs is listenAddr when the node listens on a specific host, else
// what lan (the interfaces' LAN addresses) returns.
func reachableAddrs(listenHost, listenAddr string, lan func() []string) []string {
	if ip := net.ParseIP(listenHost); listenHost != "" && (ip == nil || !ip.IsUnspecified()) {
		return []string{listenAddr}
	}
	return lan()
}

// selfHost is the host this node dials itself on.
func selfHost(listenHost string) string {
	ip := net.ParseIP(listenHost)
	if listenHost == "" || (ip != nil && ip.IsUnspecified()) {
		return "127.0.0.1"
	}
	return listenHost
}

func defaultPort(p int) int {
	if p == 0 {
		return 47800
	}
	return p
}

// wsaEADDRINUSE is Windows' WSAEADDRINUSE, which syscall.EADDRINUSE is not.
const wsaEADDRINUSE = syscall.Errno(10048)

func portError(what, proto string, port int, err error) error {
	var errno syscall.Errno
	if errors.As(err, &errno) && (errno == syscall.EADDRINUSE || errno == wsaEADDRINUSE) {
		return fmt.Errorf("service: %s port %s %d is already in use (is another rc node running?)", what, proto, port)
	}
	return fmt.Errorf("service: %s port %s %d: %w", what, proto, port, err)
}
