// Package module is what the agent and its modules share: the catalog of
// modules the agent knows, the protocol a native module speaks with the
// agent, and checking and installing a module's files.
//
// A module is a separate program the agent starts and supervises. A native
// module (a vigil program) talks to the agent over a private Unix socket in
// frames: a length, a type byte and a payload. Control frames are JSON; data
// frames reuse the wire formats the agent already has (remote-write for
// samples). The agent stamps labels, applies its limits and spools what a
// module sends; a module never talks to the server itself.
package module

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
)

// Protocol is the version of the frame protocol. A module saying another
// version in its hello is refused, so neither side guesses at the other.
const Protocol = 1

// Frame types.
const (
	// Hello: module to agent, first frame, JSON Hello.
	FrameHello byte = 1
	// Config: agent to module, after the hello and whenever settings
	// change, JSON Config.
	FrameConfig byte = 2
	// Health: module to agent, JSON Health, whenever its state changes.
	FrameHealth byte = 3
	// Samples: module to agent, a remote-write body (promwire.Encode).
	FrameSamples byte = 4
)

// MaxFrame bounds one frame, so a broken module cannot make the agent
// allocate without limit.
const MaxFrame = 16 << 20

type Hello struct {
	Name     string `json:"name"`
	Version  string `json:"version"`
	Protocol int    `json:"protocol"`
}

type Config struct {
	// IntervalSeconds is how often a collecting module reads.
	IntervalSeconds int               `json:"interval_seconds,omitempty"`
	Settings        map[string]string `json:"settings,omitempty"`
}

// Health states a module reports. Starting, failed and the others are the
// agent's to say.
const (
	Healthy  = "healthy"
	Degraded = "degraded"
)

type Health struct {
	State   string `json:"state"`
	Message string `json:"message,omitempty"`
}

var ErrFrameTooLarge = errors.New("module frame too large")

// WriteFrame writes one frame.
func WriteFrame(w io.Writer, typ byte, payload []byte) error {
	if len(payload)+1 > MaxFrame {
		return ErrFrameTooLarge
	}
	head := binary.BigEndian.AppendUint32(make([]byte, 0, 5), uint32(len(payload)+1))
	head = append(head, typ)
	if _, err := w.Write(append(head, payload...)); err != nil {
		return err
	}
	return nil
}

// ReadFrame reads one frame.
func ReadFrame(r io.Reader) (byte, []byte, error) {
	var head [4]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(head[:])
	if n == 0 {
		return 0, nil, fmt.Errorf("module frame: empty")
	}
	if n > MaxFrame {
		return 0, nil, ErrFrameTooLarge
	}
	buf := make([]byte, n)
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return buf[0], buf[1:], nil
}
