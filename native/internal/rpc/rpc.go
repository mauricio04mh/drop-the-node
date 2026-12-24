// Package rpc carries the store interface over gRPC, and only that. Which
// store gets a request, whether it is repeated and what an error means are
// decided by whoever calls it, so everything gRPC could decide on its own is
// turned off here: retries, load balancing, name resolution and proxies.
package rpc

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/mauricio04mh/drop-the-node/native/internal/dtnerr"
	"github.com/mauricio04mh/drop-the-node/native/internal/rpc/dtnv1"
	"github.com/mauricio04mh/drop-the-node/native/internal/store"
)

// Protocol is the version of the interface. It changes when a store and a
// caller of different versions would misunderstand each other.
const Protocol = 1

// Params is what every process of one system must agree on.
type Params struct {
	NumStores, Replicas int
}

// Call identifies a request: the logical operation behind it, which attempt
// of it this is (from 1), and whether a person is waiting for it.
type Call struct {
	OpID     string
	Attempt  int
	Priority store.Priority
}

const (
	keyOp        = "dtn-op-id"
	keyAttempt   = "dtn-attempt"
	keyPriority  = "dtn-priority"
	keyStore     = "dtn-store"
	keyProtocol  = "dtn-protocol"
	keyNumStores = "dtn-num-stores"
	keyReplicas  = "dtn-replicas"
)

// Dead connections are noticed by keepalive: after a partition heals, a TCP
// connection from before it can otherwise stay silent for minutes. 10 s is
// the least gRPC allows a client.
const (
	keepaliveTime    = 10 * time.Second
	keepaliveTimeout = 3 * time.Second
)

func (c Call) outgoing(ctx context.Context, name string, p Params) context.Context {
	return metadata.AppendToOutgoingContext(ctx,
		keyOp, c.OpID,
		keyAttempt, strconv.Itoa(max(1, c.Attempt)),
		keyPriority, c.Priority.String(),
		keyStore, name,
		keyProtocol, strconv.Itoa(Protocol),
		keyNumStores, strconv.Itoa(p.NumStores),
		keyReplicas, strconv.Itoa(p.Replicas),
	)
}

// opPattern keeps whatever a caller sends as op_id harmless in the logs.
var opPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func one(md metadata.MD, key string) string {
	if v := md.Get(key); len(v) == 1 {
		return v[0]
	}
	return ""
}

func parseCall(md metadata.MD) (Call, error) {
	c := Call{OpID: one(md, keyOp)}
	if !opPattern.MatchString(c.OpID) {
		return Call{}, dtnerr.Invalid("missing or malformed %s", keyOp)
	}
	n, err := strconv.Atoi(one(md, keyAttempt))
	if err != nil || n < 1 {
		return Call{}, dtnerr.Invalid("missing or malformed %s", keyAttempt).WithOp(c.OpID)
	}
	c.Attempt = n
	switch one(md, keyPriority) {
	case store.Foreground.String():
	case store.Background.String():
		c.Priority = store.Background
	default:
		return Call{}, dtnerr.Invalid("missing or malformed %s", keyPriority).WithOp(c.OpID)
	}
	return c, nil
}

// ---------------------------------------------------------------------------
// Errors

var classCodes = map[dtnerr.Class]codes.Code{
	dtnerr.ClassInvalid:        codes.InvalidArgument,
	dtnerr.ClassNotFound:       codes.NotFound,
	dtnerr.ClassUnavailable:    codes.Unavailable,
	dtnerr.ClassCorrupt:        codes.DataLoss,
	dtnerr.ClassConflict:       codes.FailedPrecondition,
	dtnerr.ClassForbidden:      codes.PermissionDenied,
	dtnerr.ClassNotImplemented: codes.Unimplemented,
}

// toStatus turns an error into a gRPC status that keeps its class and fields.
func toStatus(err error) error {
	if err == nil {
		return nil
	}
	var e *dtnerr.Error
	if !errors.As(err, &e) {
		e = dtnerr.Unavailable("%v", err)
	}
	st := status.New(classCodes[e.Class], e.Message)
	if d, derr := st.WithDetails(&dtnv1.ErrorDetail{
		Class: string(e.Class), Message: e.Message, OpId: e.OpID,
		Withdrawn: e.Withdrawn, Saturated: e.Saturated,
	}); derr == nil {
		st = d
	}
	return st.Err()
}

// fromStatus rebuilds the store's error. One without detail was not written
// by a store but by gRPC (no connection, deadline, cancellation): nobody
// knows whether the request took effect, which is what Unavailable means.
func fromStatus(err error, name, opID string) error {
	if err == nil {
		return nil
	}
	var e *dtnerr.Error
	if errors.As(err, &e) {
		return e // ours already, not from the wire
	}
	st := status.Convert(err)
	for _, d := range st.Details() {
		if d, ok := d.(*dtnv1.ErrorDetail); ok {
			if _, known := classCodes[dtnerr.Class(d.Class)]; known {
				return &dtnerr.Error{
					Class: dtnerr.Class(d.Class), Message: d.Message, OpID: d.OpId,
					Withdrawn: d.Withdrawn, Saturated: d.Saturated,
				}
			}
		}
	}
	if st.Code() == codes.Unimplemented {
		return dtnerr.NotImplemented("%s: %s", name, st.Message()).WithOp(opID)
	}
	return dtnerr.Unavailable("%s: %s: %s", name, st.Code(), st.Message()).WithOp(opID)
}

// MismatchError is a store that is not the one the member file says, or that
// runs with other parameters. It is outside the contract: it is fixed by
// changing the configuration, never by retrying.
type MismatchError struct {
	Store, Message string
	// Untrusted: it could not even prove who it is. Then what is wrong may be
	// only that address and not this configuration.
	Untrusted bool
}

func (e *MismatchError) Error() string {
	return fmt.Sprintf("%s does not match this configuration: %s", e.Store, e.Message)
}
