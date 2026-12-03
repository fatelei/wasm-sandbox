package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

type diskEntity struct {
	Hint   string `json:"content-hint"`
	Device string `json:"dev-entry"`
	Mount  string `json:"mount-point"`
}

type diskImage struct {
	Path     string       `json:"image-path"`
	Entities []diskEntity `json:"system-entities"`
}

func newAPFSWorkspace(ctx context.Context, task string, imageMiB int64) (*workspace, error) {
	// hdiutil reports physical paths, including /private for /var and /tmp.
	realTask, err := filepath.EvalSymlinks(task)
	if err != nil {
		return nil, errors.Join(err, removeEmpty(task))
	}
	w := &workspace{
		image: filepath.Join(realTask, "workspace.dmg"),
		mount: filepath.Join(realTask, "mount"),
	}
	w.guest = filepath.Join(w.mount, "work")
	removeSetup := func() error {
		if err := removeEmpty(w.mount); err != nil {
			return fmt.Errorf("preserve image %q after mount cleanup failed: %w", w.image, err)
		}
		return removeEmpty(w.image, realTask)
	}
	if err := os.Mkdir(w.mount, 0o700); err != nil {
		return nil, errors.Join(err, removeSetup())
	}

	failSetup := func(problem error) (*workspace, error) {
		// DiskImages can have attached a device before reporting an error.
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		if err := detachImageIfAttached(cleanup, w.image); err != nil {
			return nil, errors.Join(problem, fmt.Errorf("recover APFS image %q: %w", w.image, err))
		}
		return nil, errors.Join(problem, removeSetup())
	}
	setup, stop := context.WithTimeout(ctx, 2*time.Minute)
	defer stop()
	_, err = runDiskTool(setup, nil, "/usr/bin/hdiutil", "create", "-size",
		strconv.FormatInt(imageMiB, 10)+"m", "-type", "UDIF", "-layout", "GPTSPUD",
		"-fs", "Case-sensitive APFS", "-volname", "WASMWorkspace", "-nospotlight", w.image)
	if err != nil {
		return failSetup(err)
	}
	info, err := os.Stat(w.image)
	if err != nil {
		return nil, errors.Join(err, removeSetup())
	}
	if !info.Mode().IsRegular() || info.Size() != imageMiB*(1<<20) {
		return nil, errors.Join(fmt.Errorf("unexpected APFS image size %d bytes", info.Size()), removeSetup())
	}
	if err := os.Chmod(w.image, 0o600); err != nil {
		return nil, errors.Join(err, removeSetup())
	}

	plist, err := runDiskTool(setup, nil, "/usr/bin/hdiutil", "attach", "-nobrowse", "-noautoopen",
		"-mount", "required", "-mountpoint", w.mount, "-plist", w.image)
	if err != nil {
		return failSetup(err)
	}
	var attached diskImage
	if err := decodeDiskPlist(setup, plist, &attached); err != nil {
		return failSetup(err)
	}
	device := wholeDisk(attached.Entities)
	mounted := false
	for _, entity := range attached.Entities {
		if entity.Mount == w.mount {
			mounted = true
			break
		}
	}
	if device == "" || !mounted {
		return failSetup(errors.New("APFS image did not attach at its private mount point"))
	}
	var stat unix.Statfs_t
	if err := unix.Statfs(w.mount, &stat); err != nil {
		return failSetup(fmt.Errorf("inspect APFS mount: %w", err))
	}
	if unix.ByteSliceToString(stat.Fstypename[:]) != "apfs" {
		return failSetup(errors.New("workspace mount is not APFS"))
	}
	if err := os.Mkdir(w.guest, 0o700); err != nil {
		return failSetup(fmt.Errorf("create guest directory in image: %w", err))
	}

	w.unmount = func() error {
		cleanup, stop := context.WithTimeout(context.Background(), 30*time.Second)
		defer stop()
		// Look up the device by image path again so it cannot refer to an
		// unrelated disk if the image was already detached.
		return detachImageIfAttached(cleanup, w.image)
	}
	return w, nil
}

func wholeDisk(entities []diskEntity) string {
	for _, e := range entities {
		if e.Hint == "GUID_partition_scheme" {
			if number, ok := strings.CutPrefix(e.Device, "/dev/disk"); ok {
				if _, err := strconv.ParseUint(number, 10, 64); err == nil {
					return e.Device
				}
			}
		}
	}
	return ""
}

func detachImageIfAttached(ctx context.Context, imagePath string) error {
	plist, err := runDiskTool(ctx, nil, "/usr/bin/hdiutil", "info", "-plist")
	if err != nil {
		return err
	}
	var info struct {
		Images []diskImage `json:"images"`
	}
	if err := decodeDiskPlist(ctx, plist, &info); err != nil {
		return err
	}
	for _, image := range info.Images {
		if image.Path == imagePath {
			device := wholeDisk(image.Entities)
			if device == "" {
				return errors.New("attached image has no whole-disk identifier")
			}
			_, err := runDiskTool(ctx, nil, "/usr/bin/hdiutil", "detach", device)
			return err
		}
	}
	return nil
}

func decodeDiskPlist(ctx context.Context, plist []byte, dst any) error {
	data, err := runDiskTool(ctx, plist, "/usr/bin/plutil", "-convert", "json", "-o", "-", "--", "-")
	if err != nil {
		return err
	}
	if err := json.Unmarshal(data, dst); err != nil {
		return fmt.Errorf("decode disk image information: %w", err)
	}
	return nil
}

func runDiskTool(ctx context.Context, input []byte, tool string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Stdin = bytes.NewReader(input)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	data, err := cmd.Output()
	if err != nil {
		if cause := context.Cause(ctx); cause != nil {
			err = cause
		}
		diagnostic := strings.TrimSpace(stderr.String())
		if diagnostic == "" {
			diagnostic = strings.TrimSpace(string(data))
		}
		return nil, fmt.Errorf("%s %s: %w (%s)", filepath.Base(tool), args[0], err, diagnostic)
	}
	return data, nil
}
