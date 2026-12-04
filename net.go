package roomette

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/containers/gvisor-tap-vsock/pkg/types"
	"github.com/containers/gvisor-tap-vsock/pkg/virtualnetwork"
)

// Only the kernel goroutine touches guest memory. The switch queues complete
// Ethernet frames and signals the kernel's idle loop when a frame arrives.
type Network struct {
	stack  *virtualnetwork.VirtualNetwork
	wire   net.Conn
	cancel context.CancelFunc
	wake   chan struct{}
	frames chan []byte
	next   []byte
	// told: the kernel has the interrupt for the frames that are pending,
	// and has not looked at them since.
	told bool
	wg   sync.WaitGroup
	// Whether the guest has sent a frame. Before that its Ethernet device is
	// not up: nothing takes a frame for it, and one that is pending would
	// interrupt the kernel for as long as it boots.
	up atomic.Bool
}

const GatewayIP = "192.168.127.1"
const GuestIP = "192.168.127.2"

// HostIP is the host itself as the guest sees it: a connection to it reaches
// what listens on the host's loopback. The guest's DNS server knows it as
// host.containers.internal and host.docker.internal.
const HostIP = "192.168.127.254"

// Listen opens a TCP service reachable only from this VM's private network.
func (n *Network) Listen(port uint16) (net.Listener, error) {
	return n.ListenAt(GatewayIP, port)
}

// ListenAt opens a TCP service at an address outside the guest's subnet, which
// the guest reaches through its gateway. Each address has ports of its own, so
// that several of them can serve the same port.
func (n *Network) ListenAt(ip string, port uint16) (net.Listener, error) {
	return n.stack.Listen("tcp", net.JoinHostPort(ip, strconv.Itoa(int(port))))
}

// Dial connects to a TCP port of the guest. Unlike Publish, it opens no port
// on the host.
func (n *Network) Dial(ctx context.Context, port uint16) (net.Conn, error) {
	return n.stack.DialContextTCP(ctx, net.JoinHostPort(GuestIP, strconv.Itoa(int(port))))
}

// Publish forwards a host TCP or UDP address to the guest until Close.
func (n *Network) Publish(protocol, hostAddress string, guestPort uint16) error {
	if protocol != "tcp" && protocol != "udp" {
		return fmt.Errorf("unsupported protocol %q", protocol)
	}
	body, err := json.Marshal(types.ExposeRequest{Protocol: types.TransportProtocol(protocol), Local: hostAddress, Remote: net.JoinHostPort(GuestIP, strconv.Itoa(int(guestPort)))})
	if err != nil {
		return err
	}
	// The upstream port forwarder exposes its control API through an HTTP handler.
	req, err := http.NewRequest(http.MethodPost, "/services/forwarder/expose", bytes.NewReader(body))
	if err != nil {
		return err
	}
	resp := httptest.NewRecorder()
	n.stack.ServicesMux().ServeHTTP(resp, req)
	if resp.Code != http.StatusOK {
		return fmt.Errorf("publish %s/%s: %s", hostAddress, protocol, strings.TrimSpace(resp.Body.String()))
	}
	return nil
}

func NewNetwork(parent context.Context) (*Network, error) {
	internal := []types.Record{{Name: "gateway", IP: net.ParseIP(GatewayIP)}, {Name: "host", IP: net.ParseIP(HostIP)}}
	stack, err := virtualnetwork.New(&types.Configuration{
		Subnet: "192.168.127.0/24", GatewayIP: GatewayIP, GatewayMacAddress: "5a:94:ef:e4:0c:dd", MTU: 1500,
		DHCPStaticLeases: map[string]string{GuestIP: "5a:94:ef:e4:0c:ee"},
		// The gateway also answers for the host address, and connects what
		// the guest sends there to the host's own loopback.
		GatewayVirtualIPs: []string{HostIP},
		NAT:               map[string]string{HostIP: "127.0.0.1"},
		DNS:               []types.Zone{{Name: "containers.internal.", Records: internal}, {Name: "docker.internal.", Records: internal}},
	})
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(parent)
	guest, sw := net.Pipe()
	n := &Network{stack: stack, wire: guest, cancel: cancel, wake: make(chan struct{}, 1), frames: make(chan []byte, 256)}
	n.wg.Add(2)
	go func() { defer n.wg.Done(); defer sw.Close(); _ = stack.AcceptQemu(ctx, sw) }()
	go func() {
		defer n.wg.Done()
		var size [4]byte
		for {
			if _, err := io.ReadFull(guest, size[:]); err != nil {
				return
			}
			l := binary.BigEndian.Uint32(size[:])
			if l > 65535 {
				return
			}
			frame := make([]byte, l)
			if _, err := io.ReadFull(guest, frame); err != nil {
				return
			}
			if !n.up.Load() {
				// Like a link that is down: what the host sends early, such
				// as a connection to a published port, is lost and retried.
				continue
			}
			select {
			case n.frames <- frame:
			case <-ctx.Done():
				return
			default:
				// Drop on congestion, like an Ethernet receive ring. The switch
				// must keep draining while the guest is transmitting.
				continue
			}
			select {
			case n.wake <- struct{}{}:
			default:
			}
		}
	}()
	return n, nil
}

func (n *Network) Close() {
	n.cancel()
	// Wake the switch's blocking frame read so it observes cancellation.
	n.wire.SetWriteDeadline(time.Now().Add(100 * time.Millisecond))
	n.wire.Write([]byte{0, 0, 0, 0})
	n.wire.Close()
	n.wg.Wait()
	n.stack.Close()
}
func (n *Network) peek() []byte {
	if n.next == nil {
		select {
		case n.next = <-n.frames:
		default:
		}
	}
	return n.next
}

// raiseNetworkIRQ interrupts the kernel for frames that are pending, once
// until the kernel looks at them: a kernel for several CPUs takes what is
// pending wherever it lets interrupts in, and with an interrupt that
// returned whenever it read the clock it would never get to the frames.
// Only the kernel's first CPU has the network device, and calls this.
func (m *machine) raiseNetworkIRQ() {
	if n := m.net; n != nil && !n.told && len(n.peek()) > 0 {
		n.told = true
		m.raise(1 << 2)
	}
}
func (m *machine) network(name string, s []uint64) {
	n := m.net
	if n == nil {
		if name == "wasm_driver_net_init" {
			s[0] = ^uint64(0)
		} else {
			s[0] = 0
		}
		return
	}
	switch name {
	case "wasm_driver_net_init":
		m.mem.Write(s[0], []byte{0x5a, 0x94, 0xef, 0xe4, 0x0c, 0xee})
		s[0] = 0
	case "wasm_driver_net_send":
		n.up.Store(true)
		frame, ok := m.mem.Read(s[0], s[1])
		if !ok || len(frame) > 65535 {
			s[0] = 0
			return
		}
		packet := binary.BigEndian.AppendUint32(nil, uint32(len(frame)))
		packet = append(packet, frame...)
		if _, err := n.wire.Write(packet); err != nil {
			s[0] = 0
			return
		}
		s[0] = s[1]
	case "wasm_driver_net_rx_len":
		n.told = false
		s[0] = uint64(len(n.peek()))
	case "wasm_driver_net_recv":
		frame := n.peek()
		n.next, n.told = nil, false
		if s[0] != 0 {
			m.mem.Write(s[0], frame[:min(uint64(len(frame)), s[1])])
		}
		s[0] = uint64(len(frame))
	}
}
