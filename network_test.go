package unkernel

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Use a listener on the virtual gateway, so this exercises DHCP, the
// Ethernet device and TCP even on hosts with no Internet access.
func TestGuestNetwork(t *testing.T) {
	if testing.Short() {
		t.Skip("guest boot")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	n, err := NewNetwork(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer n.Close()
	ln, err := n.stack.Listen("tcp", "192.168.127.1:8080")
	if err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { fmt.Fprintln(w, "GUEST-NETWORK-OK") })}
	defer server.Close()
	go server.Serve(ln)
	var output bytes.Buffer
	init := `#!/bin/busybox sh
set -e
trap '/bin/busybox halt -f' EXIT
/bin/busybox mount -t proc proc /proc
/bin/busybox ip link set eth0 up
/bin/busybox udhcpc -f -q -n -t 3 -T 1 -i eth0 -s /configure
/bin/busybox wget -qO- http://192.168.127.1:8080/test
exec /bin/busybox poweroff -f
`
	configure := `#!/bin/busybox sh
case "$1" in
  bound|renew)
    /bin/busybox ip addr add "$ip/24" dev eth0
    /bin/busybox ip route add default via "$router"
    ;;
esac
`
	err = Run(ctx, Config{Kernel: Bundle, Network: n, Console: &output, InitFiles: map[string][]byte{"init": []byte(init), "configure": []byte(configure)}})
	if err != nil || !strings.Contains(output.String(), "GUEST-NETWORK-OK") {
		t.Fatalf("guest network: %v\n%s", err, output.String())
	}
}
