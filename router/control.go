package router

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"time"
)

// The control socket, after the linux daemon's (MIGRATION.md "Control
// protocol"): AF_UNIX stream, newline-delimited JSON, one request per line
// and one reply per line, {"verb":...,"id":N} -> {"id":N,"ok":bool,...}.
// Only root may connect (the socket is 0600 in a 0700 directory); on OpenWrt
// the command line runs as root.
//
//	hello   protocol_version            -> protocol_version, daemon_version
//	status                              -> status
//	reload  (after login, logout or a config change)
const ControlProtocolVersion = 1

// DefaultControlSocket is in RAM, gone after a reboot like the daemon's state.
const DefaultControlSocket = "/var/run/urnetwork/control.sock"

// controlLineMaxBytes bounds one request line.
const controlLineMaxBytes = 64 * 1024

// Status is what `status` reports; field names follow the linux daemon's.
type Status struct {
	DaemonVersion   string `json:"daemon_version"`
	SignedIn        bool   `json:"signed_in"`
	TunnelState     string `json:"tunnel_state"`
	ClientId        string `json:"client_id,omitempty"`
	ProviderMode    string `json:"provider_mode"`
	ProviderRunning bool   `json:"provider_running"`
	Vpn             bool   `json:"vpn"`
	LanMode         string `json:"lan_mode,omitempty"`
	Location        string `json:"location,omitempty"`
	KillSwitch      bool   `json:"kill_switch"`
	Ipv6            string `json:"ipv6,omitempty"`
	Error           string `json:"error,omitempty"`
}

// Tunnel states.
const (
	TunnelOff   = "off"
	TunnelUp    = "up"
	TunnelError = "error"
)

type controlRequest struct {
	Verb            string `json:"verb"`
	Id              int64  `json:"id"`
	ProtocolVersion int    `json:"protocol_version,omitempty"`
}

type controlReply struct {
	Id              int64   `json:"id"`
	Ok              bool    `json:"ok"`
	Error           string  `json:"error,omitempty"`
	ProtocolVersion int     `json:"protocol_version,omitempty"`
	DaemonVersion   string  `json:"daemon_version,omitempty"`
	Status          *Status `json:"status,omitempty"`
}

// controlHandler answers the verbs; the daemon implements it.
type controlHandler interface {
	status() Status
	reload() error
	version() string
}

// serveControl accepts connections until the listener closes; a connection
// idle for idle is dropped.
func serveControl(l net.Listener, h controlHandler, idle time.Duration) {
	for {
		conn, err := l.Accept()
		if err != nil {
			return
		}
		go func() {
			defer conn.Close()
			reader := bufio.NewReader(conn)
			for {
				conn.SetDeadline(time.Now().Add(idle))
				line, err := readControlLine(reader)
				if err != nil {
					return
				}
				reply := answerControl(line, h)
				b, _ := json.Marshal(reply)
				if _, err := conn.Write(append(b, '\n')); err != nil {
					return
				}
			}
		}()
	}
}

func readControlLine(r *bufio.Reader) ([]byte, error) {
	var line []byte
	for {
		chunk, isPrefix, err := r.ReadLine()
		if err != nil {
			return nil, err
		}
		line = append(line, chunk...)
		if len(line) > controlLineMaxBytes {
			return nil, errors.New("request too long")
		}
		if !isPrefix {
			return line, nil
		}
	}
}

func answerControl(line []byte, h controlHandler) controlReply {
	var req controlRequest
	if err := json.Unmarshal(line, &req); err != nil {
		return controlReply{Ok: false, Error: "bad request"}
	}
	reply := controlReply{Id: req.Id}
	switch req.Verb {
	case "hello":
		if req.ProtocolVersion < ControlProtocolVersion {
			reply.Error = fmt.Sprintf("client protocol %d is older than %d", req.ProtocolVersion, ControlProtocolVersion)
			return reply
		}
		reply.Ok, reply.ProtocolVersion, reply.DaemonVersion = true, ControlProtocolVersion, h.version()
	case "status":
		s := h.status()
		reply.Ok, reply.Status = true, &s
	case "reload":
		if err := h.reload(); err != nil {
			reply.Error = err.Error()
			return reply
		}
		reply.Ok = true
	default:
		reply.Error = "unknown verb"
	}
	return reply
}

// listenControl makes the socket: its directory 0700, the socket 0600.
func listenControl(path string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	if err := os.Chmod(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	os.Remove(path)
	l, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0o600); err != nil {
		l.Close()
		return nil, err
	}
	return l, nil
}

// ControlCall sends one verb and returns the reply.
func ControlCall(path, verb string, timeout time.Duration) (*controlReply, error) {
	conn, err := net.DialTimeout("unix", path, timeout)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(timeout))
	b, _ := json.Marshal(controlRequest{Verb: verb, Id: 1, ProtocolVersion: ControlProtocolVersion})
	if _, err := conn.Write(append(b, '\n')); err != nil {
		return nil, err
	}
	line, err := readControlLine(bufio.NewReader(conn))
	if err != nil {
		return nil, err
	}
	var reply controlReply
	if err := json.Unmarshal(line, &reply); err != nil {
		return nil, err
	}
	if !reply.Ok {
		return &reply, fmt.Errorf("%s: %s", verb, reply.Error)
	}
	return &reply, nil
}
