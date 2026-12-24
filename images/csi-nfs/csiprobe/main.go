/*
Copyright 2026 Flant JSC

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

// csiprobe is the liveness probe of the CSI controller. It calls Probe of the
// driver over the CSI socket, as the livenessprobe sidecar does, but listens on
// no port: the controller runs in the host network.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
)

func main() {
	endpoint := flag.String("endpoint", os.Getenv("CSI_ENDPOINT"), "CSI endpoint of the driver, unix:///path")
	timeout := flag.Duration("timeout", 4*time.Second, "time limit of the check")
	flag.Parse()

	ctx, cancel := context.WithTimeout(context.Background(), *timeout)
	err := probe(ctx, *endpoint)
	cancel()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func probe(ctx context.Context, endpoint string) error {
	if endpoint == "" {
		return errors.New("the CSI endpoint is not set")
	}
	conn, err := grpc.NewClient(endpoint, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		return fmt.Errorf("create a client for %s: %w", endpoint, err)
	}
	defer conn.Close()

	resp, err := csi.NewIdentityClient(conn).Probe(ctx, &csi.ProbeRequest{})
	if err != nil {
		return fmt.Errorf("probe the driver at %s: %w", endpoint, err)
	}
	if ready := resp.GetReady(); ready != nil && !ready.GetValue() {
		return errors.New("the driver is not ready")
	}
	return nil
}
