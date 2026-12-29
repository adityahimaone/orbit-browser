// Package runtime starts and stops the browser containers.
package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/adityahimaone/orbit-browser/internal/mcp"
)

const label = "orbit-browser.session"

// Spec is one container to start.
type Spec struct {
	Name     string
	Data     string // host folder of the profile's cookies
	Policy   string // host folder of the Chromium policy
	Env      map[string]string
	Password string // VNC password, given to the container by environment
}

// Running is a started container.
type Running struct {
	Name string
	// Live is the address of the noVNC web server on this host.
	Live string
}

// Tools is the browser tool program of one container.
type Tools interface {
	Tools(ctx context.Context) ([]mcp.Tool, error)
	Call(ctx context.Context, name string, args map[string]any) (mcp.Result, error)
	Close()
}

// Runtime is what the service needs from the container engine.
type Runtime interface {
	Start(ctx context.Context, s Spec) (Running, error)
	Stop(ctx context.Context, name string) error
	Cleanup(ctx context.Context) error
	// Attach starts the browser tool program inside a running container.
	Attach(ctx context.Context, name string) (Tools, error)
	// Catalogue lists the browser tools without a browser.
	Catalogue(ctx context.Context) ([]mcp.Tool, error)
	// Fill runs the sign-in helper inside the container. The secret goes over stdin only.
	Fill(ctx context.Context, name string, input []byte) ([]byte, error)
}

// Docker drives the docker command.
type Docker struct {
	Image, Network, Memory string
	Sandbox                bool
}

func run(ctx context.Context, stdin []byte, env []string, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	if stdin != nil {
		cmd.Stdin = bytes.NewReader(stdin)
	}
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errs.String())
		if len(msg) > 400 {
			msg = msg[len(msg)-400:]
		}
		return nil, fmt.Errorf("docker %s: %w: %s", args[0], err, msg)
	}
	return out.Bytes(), nil
}

// Start runs one browser container and waits until its browser answers.
func (d *Docker) Start(ctx context.Context, s Spec) (Running, error) {
	if _, err := run(ctx, nil, nil, "network", "inspect", d.Network); err != nil {
		if _, err := run(ctx, nil, nil, "network", "create", d.Network); err != nil {
			return Running{}, err
		}
	}
	data, err := filepath.Abs(s.Data)
	if err != nil {
		return Running{}, err
	}
	args := []string{"run", "-d", "--name", s.Name, "--label", label, "--network", d.Network,
		"--memory", d.Memory, "--shm-size", "512m", "--pids-limit", "1024", "--init",
		"-v", data + ":/profile", "-v", s.Policy + ":/etc/chromium/policies/managed:ro",
		"-p", "127.0.0.1::6080", "-e", "OB_VNC_PASSWORD"}
	if d.Sandbox {
		args = append(args, "--security-opt", "seccomp=unconfined")
	} else {
		args = append(args, "-e", "OB_NO_SANDBOX=1")
	}
	for k, v := range s.Env {
		args = append(args, "-e", k+"="+v)
	}
	// The password is inherited from this process, so it is not in the process list.
	if _, err := run(ctx, nil, []string{"OB_VNC_PASSWORD=" + s.Password}, append(args, d.Image)...); err != nil {
		d.Stop(context.WithoutCancel(ctx), s.Name)
		return Running{}, err
	}
	r := Running{Name: s.Name}
	if err := func() error {
		out, err := run(ctx, nil, nil, "port", s.Name, "6080/tcp")
		if err != nil {
			return err
		}
		r.Live = strings.TrimSpace(strings.Split(string(out), "\n")[0])
		for i := 0; ; i++ {
			if _, err := run(ctx, nil, nil, "exec", s.Name, "curl", "-fs", "--noproxy", "127.0.0.1", "-o", "/dev/null", "http://127.0.0.1:9222/json/version"); err == nil {
				return nil
			} else if i == 40 {
				return fmt.Errorf("the browser did not start: %w", err)
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(500 * time.Millisecond):
			}
		}
	}(); err != nil {
		if logs, e := exec.Command("docker", "logs", "--tail", "20", s.Name).CombinedOutput(); e == nil {
			err = fmt.Errorf("%w\n%s", err, logs)
		}
		d.Stop(context.WithoutCancel(ctx), s.Name)
		return Running{}, err
	}
	return r, nil
}

// Stop lets Chromium write its cookies, then removes the container.
func (d *Docker) Stop(ctx context.Context, name string) error {
	// The entrypoint ends the container when the browser was asked to close.
	c, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	run(c, nil, nil, "exec", "-u", "browser", name, "orbit-browser", "quit")
	run(ctx, nil, nil, "stop", "--time", strconv.Itoa(10), name)
	_, err := run(ctx, nil, nil, "rm", "-f", name)
	return err
}

// Cleanup removes containers left over from an earlier run.
func (d *Docker) Cleanup(ctx context.Context) error {
	out, err := run(ctx, nil, nil, "ps", "-aq", "--filter", "label="+label)
	if err != nil {
		return err
	}
	for _, id := range strings.Fields(string(out)) {
		d.Stop(ctx, id)
	}
	return nil
}

var toolCommand = []string{"playwright-mcp", "--cdp-endpoint", "http://127.0.0.1:9222", "--image-responses", "allow", "--output-dir", "/tmp/out"}

// Attach starts Playwright MCP inside the container, over stdin and stdout.
func (d *Docker) Attach(ctx context.Context, name string) (Tools, error) {
	return mcp.Start(ctx, "docker", append([]string{"exec", "-i", "-u", "browser", name}, toolCommand...)...)
}

// Catalogue asks a throwaway container for the tool list.
func (d *Docker) Catalogue(ctx context.Context) ([]mcp.Tool, error) {
	c, err := mcp.Start(ctx, "docker", append([]string{"run", "--rm", "-i", "--network", "none", "--entrypoint", toolCommand[0], d.Image}, toolCommand[1:]...)...)
	if err != nil {
		return nil, err
	}
	defer c.Close()
	return c.Tools(ctx)
}

// Fill pipes the request to the helper in the container.
func (d *Docker) Fill(ctx context.Context, name string, input []byte) ([]byte, error) {
	if !json.Valid(input) {
		return nil, fmt.Errorf("bad input")
	}
	return run(ctx, input, nil, "exec", "-i", "-u", "browser", name, "orbit-browser", "fill")
}
