// Browser serves a page that runs Linux on Roomette in the browser:
//
//	go run ./examples/browser
//
// and then open http://127.0.0.1:8080. The browser's own WebAssembly engine
// runs the kernel (roomette.wasm), and the guest's code too: translated to
// WebAssembly where it is hot, on the interpreters compiled to WebAssembly
// (./cpu) where it is not. The kernel switches its tasks with JSPI, which
// Chrome and Edge have. Add ?jit=0 to the address for the interpreters
// alone.
//
// The page boots the initramfs, which has no distro disk: it opens the
// base shell on the console, which the page shows and types into.
package main

import (
	"bytes"
	"embed"
	"flag"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/adrianliechti/roomette"
)

//go:embed web
var web embed.FS

func main() {
	addr := flag.String("addr", "127.0.0.1:8080", "address to serve the page at")
	flag.Parse()
	files, err := build()
	if err != nil {
		log.Fatal(err)
	}
	static, _ := fs.Sub(web, "web")
	served := http.FileServer(http.FS(static))
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/")
		if strings.HasSuffix(name, ".wasm") {
			w.Header().Set("Content-Type", "application/wasm")
		}
		if b, ok := files[name]; ok {
			http.ServeContent(w, r, name, time.Time{}, bytes.NewReader(b))
			return
		}
		served.ServeHTTP(w, r)
	})
	l, err := net.Listen("tcp", *addr)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Printf("Roomette in the browser: http://%s/\n", l.Addr())
	log.Fatal(http.Serve(l, nil))
}

// build makes what the page loads besides its own files: the guest CPU
// (cpu.wasm), Go's loader for it (wasm_exec.js) and the kernel.
func build() (map[string][]byte, error) {
	dir, err := os.MkdirTemp("", "roomette-browser-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	out := filepath.Join(dir, "cpu.wasm")
	cmd := exec.Command("go", "build", "-trimpath", "-o", out, "github.com/adrianliechti/roomette/examples/browser/cpu")
	cmd.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	cmd.Stderr = os.Stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("build the guest CPU: %w", err)
	}
	cpu, err := os.ReadFile(out)
	if err != nil {
		return nil, err
	}
	root, err := exec.Command("go", "env", "GOROOT").Output()
	if err != nil {
		return nil, err
	}
	loader, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(root)), "lib", "wasm", "wasm_exec.js"))
	if err != nil {
		return nil, err
	}
	return map[string][]byte{"cpu.wasm": cpu, "wasm_exec.js": loader, "roomette.wasm": roomette.Bundle}, nil
}
