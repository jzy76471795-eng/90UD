// Independent relay service. No client edges, test accounts, Frida or fixture files.
package main

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"time"
)

type serviceConfig struct {
	Listen         string           `json:"listen"`
	Certificate    string           `json:"tls_certificate"`
	PrivateKey     string           `json:"tls_private_key"`
	ControlKeyFile string           `json:"control_key_file"`
	MaxSessions    int              `json:"max_sessions"`
	UDPListen      string           `json:"udp_listen"`
	UDPPublic      string           `json:"udp_public"`
	UDPIngress     udpIngressLimits `json:"udp_ingress"`
}

// A finite diagnostic vocabulary: never print a credential, URL, native frame,
// or arbitrary error text into the launcher's persistent event journal.
func edgeExitCode(err error) string {
	if errors.Is(err, context.Canceled) {
		return "cancelled"
	}
	if errors.Is(err, io.EOF) {
		return "private_channel_eof"
	}
	var neterr net.Error
	if errors.As(err, &neterr) && neterr.Timeout() {
		return "network_timeout"
	}
	if err == nil {
		return "completed"
	}
	known := map[string]string{
		"edge transport closed": "transport_closed", "edge write deadline failed": "write_deadline",
		"probe state bound": "probe_state_bound", "probe queue bound": "probe_queue_bound",
		"probe queue closed":      "probe_queue_closed",
		"native retirement bound": "retirement_bound", "edge upstream congestion": "upstream_congestion",
		"native delivery failed": "native_delivery", "bounded edge upstream failed": "upstream_failed",
		"relay view binding mismatch": "view_binding", "relay view rolled back": "view_rollback",
		"parent IPC exchange replay": "parent_sequence", "parent game exited": "game_exited",
		"parent game process binding": "game_binding", "parent IPC frame size": "parent_frame_size",
		"bounded private startup required": "private_line_bound", "invalid private startup": "private_line_invalid",
		"single-use edge connection failed": "single_use_connection", "edge control unavailable": "control_unavailable",
	}
	if code, ok := known[err.Error()]; ok {
		return code
	}
	return "unclassified"
}

// The managed traffic policy is injected only into the release build.
var managedTrafficRelease string
var standaloneStreamRelease string
var verifiedPeerRelease string

func main() {
	pilotTrafficDefault := managedTrafficRelease == "pilot-v7" || verifiedPeerRelease == "peer-only-v1"
	mode := flag.String("mode", "relay", "relay or edge")
	config := flag.String("config", "", "server configuration path")
	ready := flag.String("ready", "", "nonsecret ready report")
	report := flag.String("report", "", "nonsecret exit report")
	stop := flag.String("stop-file", "", "optional supervisor stop marker")
	duration := flag.Duration("duration", 0, "optional bounded runtime")
	nativePayloadAudit := flag.Bool("native-payload-audit", false, "count recent native UDP payload equality in memory")
	orderedReliable := flag.Bool("managed-wss-ordered-reliable", pilotTrafficDefault, "negotiate acknowledged reliable-record references on managed WSS")
	directPartySignaling := flag.Bool("direct-party-signaling", false, "enable isolated loopback pair signaling")
	peerOnly := flag.Bool("direct-party-peer-only", verifiedPeerRelease == "peer-only-v1", "require mutually negotiated direct player UDP or WSS; never relay game payloads")
	directPartySignalingLAN := flag.Bool("direct-party-signaling-lan", false, "allow same-source RFC1918 host candidates in isolated pair signaling")
	directPilotPath := flag.String("direct-party-pilot-accounts", "", "allowlisted internal accounts for same-host direct party pilot")
	directLANPath := flag.String("direct-party-exact-lan-policy", "", "two approved private LAN UDP endpoints on the managed pilot")
	autoPeer := flag.Bool("direct-party-auto", verifiedPeerRelease == "pilot-ipv4-v1", "allow mutually approved peer WSS and automatic route choice")
	cutEnabled := flag.Bool("direct-party-drained-return", false, "enable monitored same-host handoff with matched bidirectional delivery reports")
	directRecoveryShadow := flag.Bool("direct-party-rediscovery-shadow", false, "enable authorized peer readiness checks without changing game routing")
	publicUDP := flag.Bool("direct-party-public-udp", verifiedPeerRelease == "pilot-ipv4-v1", "offer IPv4 peer discovery for consenting pilot users")
	directLANWSS := flag.Bool("direct-party-exact-lan-wss", false, "also approve the two authorized LAN tuples for mutually authenticated peer WSS")
	managedStandbyLarge := flag.Bool("managed-standby-large-probe", pilotTrafficDefault, "offer adaptive full-size UDP standby probes to pilot sessions")
	partyPush := flag.Bool("managed-party-state-stream", pilotTrafficDefault, "allow negotiated three- and four-member state streams for pilot sessions")
	standalonePush := flag.Bool("edge-party-state-stream", standaloneStreamRelease == "changes-party-v1" || verifiedPeerRelease == "peer-only-v1", "offer party state push to authenticated H2 clients without a managed media profile")
	flag.Parse()
	if *mode == "edge" {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		signals := make(chan os.Signal, 1)
		signal.Notify(signals, os.Interrupt)
		defer signal.Stop(signals)
		go func() {
			ticker := time.NewTicker(100 * time.Millisecond)
			defer ticker.Stop()
			started := time.Now()
			for {
				select {
				case <-ctx.Done():
					return
				case <-signals:
					cancel()
					return
				case <-ticker.C:
					if *duration > 0 && time.Since(started) >= *duration {
						cancel()
						return
					}
					if *stop != "" {
						if _, err := os.Stat(*stop); err == nil {
							cancel()
							return
						}
					}
				}
			}
		}()
		ended := make(chan error, 1)
		go func() { ended <- runEdgeFromStdin(ctx, os.Stdin, *ready) }()
		select {
		case <-ctx.Done():
		case err := <-ended:
			fmt.Fprintln(os.Stderr, "edge stopped code="+edgeExitCode(err))
		}
		return
	}
	if *mode != "relay" {
		fmt.Fprintln(os.Stderr, "invalid process role")
		os.Exit(2)
	}
	raw, e := os.ReadFile(*config)
	if e != nil {
		panic("configuration unavailable")
	}
	var cfg serviceConfig
	if strictJSON(raw, &cfg) != nil || cfg.Listen == "" || cfg.Certificate == "" || cfg.PrivateKey == "" || cfg.ControlKeyFile == "" {
		panic("invalid service configuration")
	}
	if cfg.MaxSessions == 0 {
		cfg.MaxSessions = 1024
	}
	if cfg.MaxSessions < 2 || cfg.MaxSessions > 4096 {
		panic("session capacity outside supported bounds")
	}
	key, e := os.ReadFile(cfg.ControlKeyFile)
	if e != nil || len(key) != 32 {
		panic("private control key unavailable")
	}
	certificate, e := tls.LoadX509KeyPair(cfg.Certificate, cfg.PrivateKey)
	if e != nil {
		panic("server TLS certificate unavailable")
	}
	var pilotAccounts map[uint32]bool
	pilotPath := *directPilotPath
	if pilotPath == "" && !*peerOnly && !*directPartySignaling && !*directPartySignalingLAN {
		executable, err := os.Executable()
		if err != nil {
			panic("relay runtime directory unavailable")
		}
		approved := filepath.Join(filepath.Dir(executable), "direct-same-host-pilot.json")
		if _, err := os.Stat(approved); err == nil {
			pilotPath = approved
		} else if !errors.Is(err, os.ErrNotExist) {
			panic("direct pilot policy could not be checked")
		}
	}
	if pilotPath != "" {
		if *directPartySignaling || *directPartySignalingLAN {
			panic("choose either a direct pilot or isolated signaling")
		}
		pilotAccounts, e = readDirectPilotAccounts(pilotPath)
		if e != nil {
			panic(e.Error())
		}
	}
	var lanEndpoints map[uint32]netip.AddrPort
	if *directLANWSS && *directLANPath == "" {
		panic("peer LAN WSS requires an exact LAN policy")
	}
	if *directLANPath != "" {
		if *directPartySignaling || *directPartySignalingLAN {
			panic("exact LAN requires managed signaling")
		}
		lanEndpoints, e = readExactLAN(*directLANPath)
		if e != nil {
			panic(e.Error())
		}
	}
	listener, e := net.Listen("tcp", cfg.Listen)
	if e != nil {
		panic("service bind failed")
	}
	service := newService(key, cfg.MaxSessions)
	service.managedStandbyLarge = pilotAccounts != nil && *managedStandbyLarge
	service.partyStateStream = pilotAccounts != nil && *partyPush
	service.standaloneStream = *standalonePush
	if *directPartySignaling || pilotAccounts != nil || lanEndpoints != nil {
		service.directParty = newDirectController(*directPartySignalingLAN)
		service.directParty.pilotAccounts = pilotAccounts
		service.directParty.lanEndpoints = lanEndpoints
		service.directParty.autoPeer = pilotAccounts != nil && *autoPeer
		service.directParty.publicUDP = pilotAccounts != nil && *publicUDP
		service.directParty.allowLANWSS = *directLANWSS
		service.directRecoveryShadow.Store(*directRecoveryShadow || *cutEnabled)
		service.directCutEnabled = pilotAccounts != nil && *cutEnabled
		service.orderedReliable = pilotAccounts != nil && *orderedReliable
	}
	if pilotAccounts != nil || lanEndpoints != nil {
		service.independentControl = true
	}
	if *peerOnly {
		// Peer-only replaces pilot enrollment with explicit authenticated
		// consent. Keep any explicit operator restriction on WAN discovery.
		auto, public := true, true
		flag.Visit(func(f *flag.Flag) {
			switch f.Name {
			case "direct-party-auto":
				auto = *autoPeer
			case "direct-party-public-udp":
				public = *publicUDP
			}
		})
		service.enablePeerOnly(auto, public, *partyPush, *managedStandbyLarge)
		service.peerRecovery = true
	}
	if *nativePayloadAudit {
		service.payloadAudit = &payloadAudit{}
	}
	if (cfg.UDPListen == "") != (cfg.UDPPublic == "") {
		panic("paired UDP listen and public endpoint required")
	}
	if cfg.UDPListen != "" {
		addr, err := net.ResolveUDPAddr("udp4", cfg.UDPListen)
		if err != nil {
			panic("invalid UDP bind")
		}
		conn, err := net.ListenUDP("udp4", addr)
		if err != nil {
			panic("UDP service bind failed")
		}
		public := cfg.UDPPublic
		if host, port, err := net.SplitHostPort(public); err == nil && port == "0" {
			public = net.JoinHostPort(host, strconv.Itoa(conn.LocalAddr().(*net.UDPAddr).Port))
		}
		if service.attachUDP(conn, public, cfg.UDPIngress) != nil {
			conn.Close()
			panic("UDP public endpoint unavailable")
		}
	}
	server := newRelayHTTPServer(service, certificate)
	errors := make(chan error, 1)
	go func() { errors <- server.ServeTLS(listener, "", "") }()
	if *ready != "" {
		b, _ := json.Marshal(map[string]any{"pid": os.Getpid(), "role": "relay", "listen": listener.Addr().String(), "boot": service.registry.boot, "protocol": "RLV2", "separate_edge_required": true})
		if os.WriteFile(*ready, b, 0600) != nil {
			panic("ready report unavailable")
		}
	}
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, os.Interrupt)
	defer signal.Stop(signals)
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	started := time.Now()
	running := true
	for running {
		select {
		case <-signals:
			running = false
		case <-errors:
			running = false
		case <-ticker.C:
			if *duration > 0 && time.Since(started) >= *duration {
				running = false
			}
			if *stop != "" {
				if _, e := os.Stat(*stop); e == nil {
					running = false
				}
			}
		}
	}
	service.close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	server.Shutdown(ctx)
	cancel()
	if *report != "" {
		b, _ := json.MarshalIndent(service.status(), "", "  ")
		if os.WriteFile(*report, b, 0600) != nil {
			fmt.Fprintln(os.Stderr, "exit report unavailable")
		}
	}
}

// Configure the HTTPS listener before serving. The handler limits HTTP/2 to
// authenticated edge control, and legacy WebSocket remains an HTTP/1.1 upgrade.
func newRelayHTTPServer(service *service, certificate tls.Certificate) *http.Server {
	service.edgeHTTPSHTTP2 = true
	return &http.Server{
		Handler:           service,
		ReadHeaderTimeout: 2 * time.Second,
		ReadTimeout:       5 * time.Second,
		WriteTimeout:      5 * time.Second,
		MaxHeaderBytes:    8192,
		TLSConfig: &tls.Config{
			Certificates: []tls.Certificate{certificate},
			MinVersion:   tls.VersionTLS12,
		},
		Protocols: edgeHTTPSProtocols(true),
	}
}
