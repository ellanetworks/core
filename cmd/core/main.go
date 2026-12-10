// SPDX-FileCopyrightText: Ella Networks Inc.
// SPDX-License-Identifier: BUSL-1.1

package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	goruntime "runtime"
	"syscall"

	"github.com/ellanetworks/core/pkg/runtime"
	"github.com/ellanetworks/core/ui"
	"golang.org/x/sys/unix"
)

const (
	mutexProfileFraction = 100
	blockProfileRateNs   = 1_000_000
)

func main() {
	log.SetOutput(os.Stderr)

	if err := noCoreDumps(); err != nil {
		log.Fatal(err)
	}

	goruntime.SetMutexProfileFraction(mutexProfileFraction)
	goruntime.SetBlockProfileRate(blockProfileRateNs)

	configFilePtr := flag.String("config", "", "The config file to be provided to the server")
	upfTokenFile := flag.String("upf-token-file", "", "Read the first-start UPF enrollment token from a file, or - for stdin")

	flag.Parse()

	if *configFilePtr == "" {
		log.Fatal("No config file provided. Use `-config` to provide a config file")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	err := runtime.Start(ctx, runtime.RuntimeConfig{
		ConfigPath:   *configFilePtr,
		UPFTokenFile: *upfTokenFile,
		EmbedFS:      ui.FrontendFS,
	})
	if err != nil {
		log.Fatal(err)
	}
}

func noCoreDumps() error {
	if err := unix.Setrlimit(unix.RLIMIT_CORE, &unix.Rlimit{}); err != nil {
		return fmt.Errorf("disable core dumps: %w", err)
	}

	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		return fmt.Errorf("disable core dumps: %w", err)
	}

	return nil
}
