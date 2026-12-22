// Command vigil-module-gpu is the GPU collector as a module: vigil-agent
// starts it when a profile asks for module gpu and the host allows it, and
// it reads the host's graphics processors (NVIDIA through nvidia-smi, AMD
// through sysfs) and hands the readings to the agent.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/ijcodelabs/vigil/internal/gpu"
	"github.com/ijcodelabs/vigil/internal/module"
	"github.com/ijcodelabs/vigil/internal/version"
)

// Settings: interval (seconds, at least 15; default 15), processes
// ("false" leaves out which processes hold GPU memory).
func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version.Version)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	conn, err := module.Dial(ctx, "gpu", version.Version)
	if err != nil {
		fmt.Fprintln(os.Stderr, "vigil-module-gpu:", err)
		os.Exit(1)
	}
	defer conn.Close()
	gc := gpu.New()
	every := apply(gc, conn.Config())
	if len(gc.Vendors()) == 0 {
		conn.Health(module.Degraded, "no GPU that can be read (no nvidia-smi, no AMD card in sysfs)")
	}
	t := time.NewTimer(0)
	for {
		select {
		case <-ctx.Done():
			return
		case _, ok := <-conn.Changed:
			if !ok {
				return // the agent closed the connection
			}
			every = apply(gc, conn.Config())
		case <-t.C:
			batch, err := gc.Collect(ctx)
			if err != nil {
				conn.Health(module.Degraded, err.Error())
			}
			ts := time.Now().UnixMilli()
			for i := range batch {
				if batch[i].TS == 0 {
					batch[i].TS = ts
				}
			}
			if err := conn.Samples(batch); err != nil {
				fmt.Fprintln(os.Stderr, "vigil-module-gpu:", err)
				return
			}
			t.Reset(every)
		}
	}
}

func apply(gc *gpu.Collector, cfg module.Config) time.Duration {
	gc.Processes = !strings.EqualFold(cfg.Settings["processes"], "false")
	every := 15 * time.Second
	if n, err := strconv.Atoi(cfg.Settings["interval"]); err == nil && time.Duration(n)*time.Second > every {
		every = time.Duration(n) * time.Second
	}
	return every
}
