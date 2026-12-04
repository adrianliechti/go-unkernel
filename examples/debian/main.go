// Debian boots the Debian image that matches the embedded kernel and runs a
// shell command in it as root.
//
//	go run ./examples/debian
//	go run ./examples/debian 'apt-get update && apt-get install -y jq'
//	go run ./examples/debian 'jq --version && uname -a'
//	go run ./examples/debian -memory 1024 'free -m'
//
// The first run downloads the Debian image of mola
// (github.com/adrianliechti/mola, about 40 MB) to the user cache directory,
// which also keeps the compiled kernel. Changes to the root file system
// persist there on a data disk.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/adrianliechti/roomette"
)

// The kernel's own /init mounts the disk labelled kwroot as a read-only root,
// overlays the disk labelled kwdata for changes, and then runs kw-init as
// PID 1. The initramfs, with the files added below, stays at /run/kw-lower.
const initScript = `#!/bin/sh
/usr/lib/kw/rc
/usr/lib/kw/net
status=0
sh /run/kw-lower/command || status=$?
/usr/lib/kw/shutdown
[ "$status" = 0 ] || exec /run/kw-lower/bin/busybox halt -f
exec /run/kw-lower/bin/busybox poweroff -f
`

// If Debian cannot be mounted, /init falls back to an interactive shell that
// would wait for input forever. Report why and stop instead.
const rescueScript = `cat /run/kw-base /run/kw-overlay.msg 2>/dev/null
exec /bin/busybox halt -f
`

func main() {
	memory := flag.Int64("memory", 0, fmt.Sprintf("guest memory in MiB, from %d to %d (0: %d)", roomette.MinMemory>>20, roomette.MaxMemory>>20, roomette.DefaultMemory>>20))
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, flag.Args(), *memory<<20); err != nil {
		log.Fatal(err)
	}
}

func run(ctx context.Context, args []string, memory int64) error {
	command := "cat /etc/os-release"
	if len(args) > 0 {
		command = strings.Join(args, " ")
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return err
	}
	dir := filepath.Join(cache, "roomette")

	image, err := debianImage(ctx, dir)
	if err != nil {
		return err
	}
	root, err := openDisk(image, true)
	if err != nil {
		return err
	}
	defer root.File.Close()

	path, err := dataDisk(dir)
	if err != nil {
		return err
	}
	data, err := openDisk(path, false)
	if err != nil {
		return err
	}
	defer data.File.Close()

	network, err := roomette.NewNetwork(ctx)
	if err != nil {
		return err
	}
	defer network.Close()

	return roomette.Run(ctx, roomette.Config{
		Kernel:  roomette.Bundle,
		Console: os.Stdout,
		Network: network,
		Disks:   []roomette.Disk{root, data},
		Memory:  memory,
		InitFiles: map[string][]byte{
			// Files below kw/layer/ are overlaid on the Debian root.
			"kw/layer/usr/local/sbin/":        nil,
			"kw/layer/usr/local/sbin/kw-init": []byte(initScript),
			"command":                         []byte(command + "\n"),
			"etc/inittab":                     []byte("::sysinit:/bin/sh /rescue\n"),
			"rescue":                          []byte(rescueScript),
		},
	})
}

// openDisk attaches a file as a block device of whole 512-byte sectors.
func openDisk(path string, readOnly bool) (roomette.Disk, error) {
	mode := os.O_RDWR
	if readOnly {
		mode = os.O_RDONLY
	}
	f, err := os.OpenFile(path, mode, 0)
	if err != nil {
		return roomette.Disk{}, err
	}
	info, err := f.Stat()
	if err != nil {
		f.Close()
		return roomette.Disk{}, err
	}
	return roomette.Disk{File: f, Size: info.Size(), ReadOnly: readOnly}, nil
}

// debianImage returns the debian.erofs that mola builds for Roomette, which
// the first run downloads from mola's main branch. Delete the file to fetch
// the current one.
func debianImage(ctx context.Context, dir string) (string, error) {
	path := filepath.Join(dir, "debian.erofs")
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	fmt.Fprintln(os.Stderr, "Downloading Debian from mola")
	const url = "https://raw.githubusercontent.com/adrianliechti/mola/main/shell/assets/debian.erofs"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return "", err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("download %s: %s", url, resp.Status)
	}
	return path, createFile(path, func(f *os.File) error {
		_, err := io.Copy(f, resp.Body)
		return err
	})
}

// dataDisk returns a 4 GiB sparse ext4 disk seeded from the template that the
// kernel carries. Only one guest may use it at a time.
func dataDisk(dir string) (string, error) {
	path := filepath.Join(dir, "data.ext4")
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	template, err := roomette.DataDiskTemplate(roomette.Bundle)
	if err != nil {
		return "", err
	}
	return path, createFile(path, func(f *os.File) error {
		// Windows allocates the full size unless the file is first marked
		// sparse with FSCTL_SET_SPARSE.
		if err := f.Truncate(4 << 30); err != nil {
			return err
		}
		return roomette.Seed(f, template)
	})
}

// createFile fills a temporary file and renames it into place, so that an
// interrupted run leaves no partial image or disk behind.
func createFile(path string, fill func(*os.File) error) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".partial-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = fill(f)
	if e := f.Close(); err == nil {
		err = e
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
