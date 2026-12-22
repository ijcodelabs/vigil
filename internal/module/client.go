package module

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/ijcodelabs/vigil/internal/model"
	"github.com/ijcodelabs/vigil/internal/promwire"
)

// SocketEnv names the environment variable the agent sets to the module's
// socket.
const SocketEnv = "VIGIL_MODULE_SOCKET"

// Conn is a native module's side of the connection to the agent.
type Conn struct {
	c  net.Conn
	mu sync.Mutex // writes

	cfgMu sync.Mutex
	cfg   Config
	// Changed receives a value whenever the agent sends new settings.
	Changed chan struct{}
}

// Dial connects to the agent at the socket in SocketEnv and says hello.
// It waits for the first config, so the module starts with its settings.
func Dial(ctx context.Context, name, version string) (*Conn, error) {
	path := os.Getenv(SocketEnv)
	if path == "" {
		return nil, errors.New(SocketEnv + " is not set: a module is started by vigil-agent")
	}
	var d net.Dialer
	c, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, err
	}
	m := &Conn{c: c, Changed: make(chan struct{}, 1)}
	hello, _ := json.Marshal(Hello{Name: name, Version: version, Protocol: Protocol})
	if err := m.send(FrameHello, hello); err != nil {
		c.Close()
		return nil, err
	}
	c.SetReadDeadline(time.Now().Add(30 * time.Second))
	typ, body, err := ReadFrame(c)
	if err != nil {
		c.Close()
		return nil, fmt.Errorf("waiting for the agent's config: %w", err)
	}
	if typ != FrameConfig {
		c.Close()
		return nil, fmt.Errorf("the agent sent frame %d before its config", typ)
	}
	if err := json.Unmarshal(body, &m.cfg); err != nil {
		c.Close()
		return nil, err
	}
	c.SetReadDeadline(time.Time{})
	go m.read()
	return m, nil
}

// read takes later configs until the agent closes the connection; then the
// module exits (Done).
func (m *Conn) read() {
	defer m.c.Close()
	for {
		typ, body, err := ReadFrame(m.c)
		if err != nil {
			close(m.Changed)
			return
		}
		if typ != FrameConfig {
			continue
		}
		var cfg Config
		if json.Unmarshal(body, &cfg) == nil {
			m.cfgMu.Lock()
			m.cfg = cfg
			m.cfgMu.Unlock()
			select {
			case m.Changed <- struct{}{}:
			default:
			}
		}
	}
}

// Config returns the settings in force.
func (m *Conn) Config() Config {
	m.cfgMu.Lock()
	defer m.cfgMu.Unlock()
	return m.cfg
}

func (m *Conn) send(typ byte, payload []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.c.SetWriteDeadline(time.Now().Add(30 * time.Second))
	return WriteFrame(m.c, typ, payload)
}

// Samples hands samples to the agent, which labels, limits and spools them.
func (m *Conn) Samples(batch []model.Sample) error {
	if len(batch) == 0 {
		return nil
	}
	return m.send(FrameSamples, promwire.Encode(batch))
}

// Health tells the agent the module's state.
func (m *Conn) Health(state, message string) error {
	b, _ := json.Marshal(Health{State: state, Message: message})
	return m.send(FrameHealth, b)
}

func (m *Conn) Close() error { return m.c.Close() }
