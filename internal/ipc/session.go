// Copyright 2026 Furkan Anıl Öztaş
// SPDX-License-Identifier: Apache-2.0

package ipc

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"time"
)

// ErrOwnerUnavailable means no compatible leader accepted the session.
// The caller still owns its untouched stdio stream.
var ErrOwnerUnavailable = errors.New("no compatible scheduler owns the IPC socket")

type delegationEnvKey struct{}

// DelegationEnv returns only the recursion policy of this stdio client.
func DelegationEnv(ctx context.Context) []string {
	if env, ok := ctx.Value(delegationEnvKey{}).([]string); ok {
		return env
	}
	return []string{
		"AHENK_CHILD_SESSION=" + os.Getenv("AHENK_CHILD_SESSION"),
		"AHENK_CHILD_DEPTH=" + os.Getenv("AHENK_CHILD_DEPTH"),
		"AHENK_MAX_DEPTH=" + os.Getenv("AHENK_MAX_DEPTH"),
	}
}

// The fixed-size preface precedes MCP traffic. A legacy MCP-only peer cannot
// acknowledge it. Only a positive acknowledgment permits forwarding stdin.
type sessionHeader struct {
	Scope    [64]byte
	Child    uint8
	Depth    int64
	MaxDepth int64
}

func openSession(conn net.Conn, scope string) error {
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return err
	}
	var h sessionHeader
	copy(h.Scope[:], scope)
	if strings.TrimSpace(os.Getenv("AHENK_CHILD_SESSION")) == "1" {
		h.Child = 1
	}
	// Treat overflow or invalid values as absent, just like CheckRecursionGuard.
	h.Depth = parseDepth("AHENK_CHILD_DEPTH")
	h.MaxDepth = parseDepth("AHENK_MAX_DEPTH")
	if err := binary.Write(conn, binary.BigEndian, h); err != nil {
		return err
	}
	var ack [1]byte
	if _, err := io.ReadFull(conn, ack[:]); err != nil || ack[0] != 1 {
		return ErrOwnerUnavailable
	}
	return conn.SetDeadline(time.Time{})
}

func parseDepth(key string) int64 {
	v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(key)))
	if err != nil || v < 0 {
		return 0
	}
	return int64(v)
}

func acceptSession(ctx context.Context, conn net.Conn, scope string) (context.Context, error) {
	if err := conn.SetDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return ctx, err
	}
	var h sessionHeader
	if err := binary.Read(conn, binary.BigEndian, &h); err != nil {
		return ctx, err
	}
	if string(h.Scope[:]) != scope || h.Child > 1 || h.Depth < 0 || h.MaxDepth < 0 {
		return ctx, ErrOwnerUnavailable
	}
	if _, err := conn.Write([]byte{1}); err != nil {
		return ctx, err
	}
	env := []string{
		"AHENK_CHILD_SESSION=" + strconv.Itoa(int(h.Child)),
		"AHENK_CHILD_DEPTH=" + strconv.FormatInt(h.Depth, 10),
		"AHENK_MAX_DEPTH=" + strconv.FormatInt(h.MaxDepth, 10),
	}
	return context.WithValue(ctx, delegationEnvKey{}, env), conn.SetDeadline(time.Time{})
}
