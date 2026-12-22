package procfs

import (
	"errors"
	"io/fs"
	"strconv"
	"strings"
	"time"

	"github.com/mmgghh/process-manager/internal/model"
)

const maxSmapsBytes = 1 << 20

type smapsReadings struct {
	pss     model.Reading[uint64]
	pssSwap model.Reading[uint64]
	swap    model.Reading[uint64]
	state   model.DataState
	reason  string
}

func (r *Reader) readSmapsRollup(pid int, now time.Time) smapsReadings {
	path := r.pidPath(pid, "smaps_rollup")
	data, truncated, err := r.readBoundedFile(path, maxSmapsBytes)
	if err != nil {
		state := model.Unavailable
		reason := "smaps_rollup unavailable"
		if errors.Is(err, fs.ErrPermission) {
			state = model.Denied
			reason = "smaps_rollup permission denied"
		}
		reading := model.Reading[uint64]{State: state, Reason: reason, ObservedAt: now}
		return smapsReadings{
			pss:     reading,
			pssSwap: reading,
			swap:    reading,
			state:   state,
			reason:  reason,
		}
	}

	pss, hasPSS, pssErr := parseSmapsField(data, "Pss")
	pssSwap, hasPSSSwap, pssSwapErr := parseSmapsField(data, "SwapPss")
	if !hasPSSSwap && pssSwapErr == nil {
		pssSwap, hasPSSSwap, pssSwapErr = parseSmapsField(data, "Pss_Swap")
	}
	swap, hasSwap, swapErr := parseSmapsField(data, "Swap")

	nowReading := func(value uint64, has bool, fieldErr error) model.Reading[uint64] {
		if fieldErr != nil {
			return model.Reading[uint64]{State: model.Incomplete, Reason: "invalid smaps field", ObservedAt: now}
		}
		if !has {
			return model.Reading[uint64]{State: model.Unavailable, Reason: "smaps field unavailable", ObservedAt: now}
		}
		return model.Reading[uint64]{Value: value, State: model.Measured, ObservedAt: now}
	}
	out := smapsReadings{
		pss:     nowReading(pss, hasPSS, pssErr),
		pssSwap: nowReading(pssSwap, hasPSSSwap, pssSwapErr),
		swap:    nowReading(swap, hasSwap, swapErr),
	}
	if truncated {
		for _, reading := range []*model.Reading[uint64]{&out.pss, &out.pssSwap, &out.swap} {
			reading.State = model.Incomplete
			if reading.Reason == "" {
				reading.Reason = "smaps_rollup truncated"
			}
		}
		out.state = model.Incomplete
		out.reason = "smaps_rollup truncated"
		return out
	}
	switch {
	case out.pss.State != model.Measured:
		out.state = out.pss.State
		out.reason = out.pss.Reason
	case out.pssSwap.State != model.Measured:
		out.state = out.pssSwap.State
		out.reason = out.pssSwap.Reason
	case out.swap.State != model.Measured:
		out.state = out.swap.State
		out.reason = out.swap.Reason
	default:
		out.state = model.Measured
	}
	return out
}

func parseSmapsField(data []byte, key string) (uint64, bool, error) {
	prefix := key + ":"
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, prefix) {
			continue
		}
		value := strings.TrimSpace(strings.TrimPrefix(line, prefix))
		fields := strings.Fields(value)
		if len(fields) == 0 {
			return 0, false, errors.New("procfs: empty smaps field")
		}
		n, err := strconv.ParseUint(fields[0], 10, 64)
		if err != nil || n > ^uint64(0)/1024 {
			return 0, false, errors.New("procfs: invalid smaps field")
		}
		if len(fields) > 1 && fields[1] != "kB" {
			return 0, false, errors.New("procfs: unsupported smaps unit")
		}
		return n * 1024, true, nil
	}
	return 0, false, nil
}
