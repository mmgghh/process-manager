package procfs

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/bits"
	"strconv"
	"strings"
)

const (
	atNull    = 0
	atCLKTCK  = 17
	maxAuxvIn = 64 << 10
)

// ParseCmdline preserves NUL-delimited argv boundaries and raw non-UTF-8
// bytes. A single trailing NUL is a terminator, not an empty argument.
func ParseCmdline(data []byte) []string {
	if len(data) == 0 {
		return nil
	}
	if data[len(data)-1] == 0 {
		data = data[:len(data)-1]
	}
	parts := splitNUL(data)
	args := make([]string, len(parts))
	for i, part := range parts {
		args[i] = string(part)
	}
	return args
}

func splitNUL(data []byte) [][]byte {
	var parts [][]byte
	start := 0
	for i, b := range data {
		if b == 0 {
			parts = append(parts, data[start:i])
			start = i + 1
		}
	}
	parts = append(parts, data[start:])
	return parts
}

// ReadCLKTCK parses AT_CLKTCK from a Linux auxiliary vector stream.
func ReadCLKTCK(auxv io.Reader) (uint64, error) {
	wordSize := bits.UintSize / 8
	pair := make([]byte, wordSize*2)
	read := 0
	for {
		if read >= maxAuxvIn {
			return 0, errors.New("procfs: auxv limit exceeded")
		}
		_, err := io.ReadFull(auxv, pair)
		if err != nil {
			if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
				return 0, errors.New("procfs: AT_CLKTCK not found")
			}
			return 0, errors.New("procfs: auxv read failed")
		}
		read += len(pair)
		typ := readAuxvWord(pair[:wordSize], wordSize)
		value := readAuxvWord(pair[wordSize:], wordSize)
		if typ == atNull {
			return 0, errors.New("procfs: AT_CLKTCK not found")
		}
		if typ == atCLKTCK {
			if value == 0 || value > 1_000_000 {
				return 0, errors.New("procfs: invalid AT_CLKTCK")
			}
			return value, nil
		}
	}
}

func readAuxvWord(b []byte, wordSize int) uint64 {
	if wordSize == 8 {
		return binary.NativeEndian.Uint64(b)
	}
	return uint64(binary.NativeEndian.Uint32(b[:4]))
}

// Status is the parsed subset of /proc/<pid>/status.
type Status struct {
	UID        uint32
	HasUID     bool
	NSpid      []int
	VmRSS      uint64
	HasVmRSS   bool
	VmSwap     uint64
	HasVmSwap  bool
	Threads    int
	HasThreads bool
}

// ParseStatus parses effective UID, nested PIDs, and memory fields from status.
func ParseStatus(data []byte) (Status, error) {
	var st Status
	lines := strings.Split(string(data), "\n")
	for _, line := range lines {
		line = strings.TrimSuffix(line, "\r")
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		switch key {
		case "Uid":
			fields := strings.Fields(value)
			if len(fields) < 2 {
				return st, errors.New("procfs: invalid status uid")
			}
			uid, err := strconv.ParseUint(fields[1], 10, 32)
			if err != nil {
				return st, errors.New("procfs: invalid status uid")
			}
			st.UID = uint32(uid)
			st.HasUID = true
		case "NSpid":
			fields := strings.Fields(value)
			st.NSpid = st.NSpid[:0]
			for _, field := range fields {
				pid, err := strconv.Atoi(field)
				if err != nil || pid < 0 {
					return st, errors.New("procfs: invalid status nspid")
				}
				st.NSpid = append(st.NSpid, pid)
			}
		case "VmRSS":
			bytes, err := parseStatusKB(value)
			if err != nil {
				return st, err
			}
			st.VmRSS = bytes
			st.HasVmRSS = true
		case "VmSwap":
			bytes, err := parseStatusKB(value)
			if err != nil {
				return st, err
			}
			st.VmSwap = bytes
			st.HasVmSwap = true
		case "Threads":
			n, err := strconv.Atoi(strings.TrimSpace(value))
			if err != nil || n < 0 {
				return st, errors.New("procfs: invalid status threads")
			}
			st.Threads = n
			st.HasThreads = true
		}
	}
	return st, nil
}

func parseStatusKB(value string) (uint64, error) {
	fields := strings.Fields(value)
	if len(fields) == 0 {
		return 0, errors.New("procfs: empty status memory field")
	}
	n, err := strconv.ParseUint(fields[0], 10, 64)
	if err != nil || n > ^uint64(0)/1024 {
		return 0, errors.New("procfs: invalid status memory field")
	}
	if len(fields) > 1 && fields[1] != "kB" {
		return 0, fmt.Errorf("procfs: unsupported status unit")
	}
	return n * 1024, nil
}
