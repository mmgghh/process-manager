package sockets

import (
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

// SocketRates computes per-socket TCP byte rates for every visible TCP
// socket, without requiring a target process. UDP sockets are omitted because
// no sampled TCP counters exist for them. First samples, resets, shared
// ownership, and missing counters retain explicit states.
func SocketRates(prev, cur model.SocketSnapshot, owners model.OwnerMap) model.RateSnapshot {
	result := model.RateSnapshot{
		ObservedAt: cur.ObservedAt,
		State:      model.Measured,
		Rates:      make(map[model.SocketID]model.SocketRate),
	}
	if cur.State != model.Measured {
		result.State = cur.State
		result.Reason = cur.Reason
		return result
	}
	var window time.Duration
	if prev.State == model.Measured && !prev.ObservedAt.IsZero() && !cur.ObservedAt.IsZero() && !cur.ObservedAt.Before(prev.ObservedAt) {
		window = cur.ObservedAt.Sub(prev.ObservedAt)
	}
	result.Window = window
	prevByID := make(map[model.SocketID]model.Socket, len(prev.Sockets))
	if prev.State == model.Measured {
		for _, sock := range prev.Sockets {
			prevByID[sock.ID] = sock
		}
	}
	hasPrev := prev.State == model.Measured && !prev.ObservedAt.IsZero()

	anyUnavailable, anyIncomplete, anyWaiting := false, false, false
	reason := ""
	for _, sock := range cur.Sockets {
		if sock.ID.Transport != model.TransportTCP {
			continue
		}
		sockOwners := owners[sock.ID]
		if owners == nil {
			sockOwners = sock.Owners
		}
		rate := model.SocketRate{
			Owners: append([]model.ProcessID(nil), sockOwners...),
			Shared: len(sockOwners) > 1,
		}
		prevSock, hasSockPrev := prevByID[sock.ID]
		if !hasPrev {
			hasSockPrev = false
		}
		sent := counterRate(prevSock.BytesAcked, hasSockPrev, sock.BytesAcked, window, cur.ObservedAt)
		received := counterRate(prevSock.BytesReceived, hasSockPrev, sock.BytesReceived, window, cur.ObservedAt)
		rate.Sent = sent
		rate.Received = received
		state, note := combineReadingStates(sent, received)
		if rate.Shared {
			rate.State = model.Incomplete
			if note == "" {
				note = "shared socket counters cover all owners"
			}
			rate.Reason = note
		} else {
			rate.State = state
			rate.Reason = note
		}
		result.Rates[sock.ID] = rate
		switch {
		case rate.State == model.Unavailable:
			anyUnavailable = true
		case rate.State == model.Incomplete:
			anyIncomplete = true
		case rate.State == model.Waiting:
			anyWaiting = true
		}
		if reason == "" && rate.Reason != "" {
			reason = rate.Reason
		}
	}
	if len(result.Rates) == 0 {
		result.State = model.Measured
		return result
	}
	switch {
	case anyUnavailable:
		result.State = model.Incomplete
	case anyIncomplete:
		result.State = model.Incomplete
	case anyWaiting:
		result.State = model.Waiting
	default:
		result.State = model.Measured
	}
	result.Reason = reason
	return result
}
