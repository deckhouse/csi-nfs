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

package main

import (
	"context"
	"net"
	"path/filepath"
	"testing"
	"time"

	"github.com/container-storage-interface/spec/lib/go/csi"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/types/known/wrapperspb"
)

type identity struct {
	csi.UnimplementedIdentityServer
	ready *wrapperspb.BoolValue
	hang  bool
}

func (i identity) Probe(ctx context.Context, _ *csi.ProbeRequest) (*csi.ProbeResponse, error) {
	if i.hang {
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return &csi.ProbeResponse{Ready: i.ready}, nil
}

func serve(t *testing.T, i identity) string {
	t.Helper()
	socket := filepath.Join(t.TempDir(), "csi.sock")
	l, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	s := grpc.NewServer()
	csi.RegisterIdentityServer(s, i)
	go func() { _ = s.Serve(l) }()
	t.Cleanup(s.Stop)
	return "unix://" + socket
}

func TestProbe(t *testing.T) {
	for name, tc := range map[string]struct {
		endpoint string
		wantErr  bool
	}{
		"ready":       {serve(t, identity{ready: wrapperspb.Bool(true)}), false},
		"unspecified": {serve(t, identity{}), false},
		"not ready":   {serve(t, identity{ready: wrapperspb.Bool(false)}), true},
		"hung":        {serve(t, identity{hang: true}), true},
		"no socket":   {"unix://" + filepath.Join(t.TempDir(), "absent.sock"), true},
		"not set":     {"", true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			if err := probe(ctx, tc.endpoint); (err != nil) != tc.wantErr {
				t.Fatalf("probe() = %v, want an error: %t", err, tc.wantErr)
			}
		})
	}
}
