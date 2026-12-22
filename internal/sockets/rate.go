package sockets

import (
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

// Rates computes per-socket TCP byte-per-second deltas for sockets owned by
// the pinned target process. UDP sockets are never assigned a rate.
func Rates(prev, cur model.SocketSnapshot, owners model.OwnerMap, target model.ProcessID) model.RateSnapshot {
	result := model.RateSnapshot{
		ObservedAt: cur.ObservedAt,
		State:      model.Measured,
		Rates:      make(map[model.SocketID]model.SocketRate),
	}
	if target.IsZero() {
		result.State = model.Incomplete
		result.Reason = "missing target identity"
		return result
	}
	if cur.State != model.Measured {
		result.State = cur.State
		result.Reason = cur.Reason
		return result
	}
	var window time.Duration
	if !prev.ObservedAt.IsZero() && !cur.ObservedAt.IsZero() && !cur.ObservedAt.Before(prev.ObservedAt) {
		window = cur.ObservedAt.Sub(prev.ObservedAt)
	}
	result.Window = window
	prevByID := make(map[model.SocketID]model.Socket, len(prev.Sockets))
	for _, sock := range prev.Sockets {
		prevByID[sock.ID] = sock
	}

	var reason string
	allWaiting := true
	anyUnavailable := false
	anyIncomplete := false
	for _, sock := range cur.Sockets {
		if sock.ID.Transport != model.TransportTCP {
			continue
		}
		sockOwners := owners[sock.ID]
		if owners == nil {
			sockOwners = sock.Owners
		}
		if !containsProcessID(sockOwners, target) {
			continue
		}
		rate := model.SocketRate{Owners: append([]model.ProcessID(nil), sockOwners...)}
		if len(sockOwners) > 1 {
			rate.Shared = true
		}
		prevSock, hasPrev := prevByID[sock.ID]
		sent := counterRate(prevSock.BytesAcked, hasPrev, sock.BytesAcked, window, cur.ObservedAt)
		received := counterRate(prevSock.BytesReceived, hasPrev, sock.BytesReceived, window, cur.ObservedAt)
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
		if rate.State == model.Unavailable || state == model.Unavailable {
			anyUnavailable = true
		}
		if rate.State != model.Waiting {
			allWaiting = false
		}
		if rate.State == model.Incomplete {
			anyIncomplete = true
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
	case allWaiting:
		result.State = model.Waiting
	default:
		result.State = model.Measured
	}
	result.Reason = reason
	return result
}

func containsProcessID(list []model.ProcessID, target model.ProcessID) bool {
	for _, id := range list {
		if id == target {
			return true
		}
	}
	return false
}

func counterRate(previous model.Reading[uint64], hasPrevious bool, current model.Reading[uint64], window time.Duration, observedAt time.Time) model.Reading[uint64] {
	if current.State != model.Measured {
		state := current.State
		reason := current.Reason
		if reason == "" {
			reason = "counter unavailable"
		}
		return model.Reading[uint64]{State: state, Reason: reason, ObservedAt: observedAt}
	}
	if !hasPrevious {
		return model.Reading[uint64]{State: model.Waiting, Reason: "first sample", ObservedAt: observedAt}
	}
	if previous.State != model.Measured {
		state := previous.State
		reason := previous.Reason
		if reason == "" {
			reason = "counter unavailable"
		}
		return model.Reading[uint64]{State: state, Reason: reason, ObservedAt: observedAt}
	}
	if window <= 0 {
		return model.Reading[uint64]{State: model.Waiting, Reason: "no elapsed window", ObservedAt: observedAt}
	}
	if current.Value < previous.Value {
		return model.Reading[uint64]{State: model.Waiting, Reason: "counter reset", ObservedAt: observedAt}
	}
	delta := current.Value - previous.Value
	rate := uint64(float64(delta) / window.Seconds())
	return model.Reading[uint64]{
		Value:      rate,
		State:      model.Measured,
		ObservedAt: observedAt,
		Window:     window,
	}
}

func combineReadingStates(sent, received model.Reading[uint64]) (model.DataState, string) {
	for _, reading := range []model.Reading[uint64]{sent, received} {
		if reading.State == model.Unavailable || reading.State == model.Denied {
			reason := reading.Reason
			if reason == "" {
				reason = "counter unavailable"
			}
			return model.Unavailable, reason
		}
	}
	for _, reading := range []model.Reading[uint64]{sent, received} {
		if reading.State == model.Incomplete {
			reason := reading.Reason
			if reason == "" {
				reason = "incomplete counter"
			}
			return model.Incomplete, reason
		}
	}
	if sent.State == model.Waiting || received.State == model.Waiting {
		reason := sent.Reason
		if reason == "" {
			reason = received.Reason
		}
		if reason == "" {
			reason = "waiting"
		}
		return model.Waiting, reason
	}
	return model.Measured, ""
}
