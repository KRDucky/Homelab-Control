// SPDX-FileCopyrightText: 2026 The Homelab Control Authors
//
// SPDX-License-Identifier: GPL-3.0-or-later

package api

import (
	"net"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"homelab-control/backend/internal/auth"
	"homelab-control/backend/internal/broker/proto"
	"homelab-control/backend/internal/brokerclient"
)

func TestMountApplyTransportFailure(t *testing.T) {
	for _, tc := range []struct {
		name        string
		readRequest bool
		status      int
		code        string
	}{
		{"dial failed", false, http.StatusServiceUnavailable, "broker_unavailable"},
		{"reply lost", true, http.StatusBadGateway, "outcome_unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			socket := filepath.Join(t.TempDir(), "broker")
			var read chan error
			if tc.readRequest {
				ln, err := net.Listen("unix", socket)
				if err != nil {
					t.Fatal(err)
				}
				defer ln.Close()
				read = make(chan error, 1)
				go func() {
					conn, err := ln.Accept()
					if err == nil {
						defer conn.Close()
						err = proto.ReadFrame(conn, &proto.Request{}, proto.MaxRequest)
					}
					read <- err
				}()
			}
			h := harnessWith(t, nil, []string{auth.ScopeStorageMount})
			h.srv.WithBroker(&brokerclient.Client{Socket: socket})
			rr := h.post("/api/v1/storage/mount/apply", `{"path":"/mnt/data","token":"`+validToken+`"}`)
			if rr.Code != tc.status || !strings.Contains(rr.Body.String(), tc.code) || strings.Contains(rr.Body.String(), "may or may not") != tc.readRequest {
				t.Fatalf("%d %s", rr.Code, rr.Body)
			}
			if !strings.Contains(h.audit.String(), `"outcome":"`+tc.code+`"`) {
				t.Fatal(h.audit.String())
			}
			if tc.readRequest {
				if err := <-read; err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}
