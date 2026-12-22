package sockets

import (
	"os"
	"sort"
	"strconv"
	"strings"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

// OwnerFilter optionally limits an ownership scan to one process.
type OwnerFilter struct {
	PID int
}

// Owners resolves visible process FD symlinks to sockets in snap. Shared
// sockets retain every visible owner; unowned sockets are absent from the map.
func Owners(root procfs.Root, snap model.SocketSnapshot, filter OwnerFilter) model.OwnerMap {
	owners := make(model.OwnerMap)
	if root == "" {
		root = procfs.DefaultRoot
	}
	byInode := make(map[uint64][]model.SocketID, len(snap.Sockets))
	for _, sock := range snap.Sockets {
		if sock.ID.Inode == 0 {
			continue
		}
		byInode[sock.ID.Inode] = append(byInode[sock.ID.Inode], sock.ID)
	}
	if len(byInode) == 0 {
		return owners
	}
	bootID, err := root.ReadBootID()
	if err != nil || bootID == "" {
		return owners
	}

	var pids []int
	if filter.PID > 0 {
		pids = []int{filter.PID}
	} else {
		entries, err := os.ReadDir(root.Path())
		if err != nil {
			return owners
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			pid, err := strconv.Atoi(entry.Name())
			if err != nil || pid <= 0 {
				continue
			}
			pids = append(pids, pid)
		}
		sort.Ints(pids)
	}

	seen := make(map[model.SocketID]map[model.ProcessID]bool)
	for _, pid := range pids {
		startTicks, err := root.ReadStartTicks(pid)
		if err != nil {
			continue
		}
		processID := model.ProcessID{BootID: bootID, PID: pid, StartTicks: startTicks}
		if processID.Validate() != nil {
			continue
		}
		fdDir := root.Path(strconv.Itoa(pid), "fd")
		fdEntries, err := os.ReadDir(fdDir)
		if err != nil {
			continue
		}
		for _, fdEntry := range fdEntries {
			target, err := os.Readlink(fdDir + "/" + fdEntry.Name())
			if err != nil {
				continue
			}
			inode, ok := parseSocketInode(target)
			if !ok {
				continue
			}
			for _, socketID := range byInode[inode] {
				seenSet := seen[socketID]
				if seenSet == nil {
					seenSet = make(map[model.ProcessID]bool)
					seen[socketID] = seenSet
				}
				if seenSet[processID] {
					continue
				}
				seenSet[processID] = true
				owners[socketID] = append(owners[socketID], processID)
			}
		}
	}
	for id := range owners {
		list := owners[id]
		sort.Slice(list, func(i, j int) bool {
			if list[i].PID != list[j].PID {
				return list[i].PID < list[j].PID
			}
			return list[i].StartTicks < list[j].StartTicks
		})
		owners[id] = list
	}
	return owners
}

func parseSocketInode(target string) (uint64, bool) {
	if !strings.HasPrefix(target, "socket:[") || !strings.HasSuffix(target, "]") {
		return 0, false
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(target, "socket:["), "]")
	if inner == "" {
		return 0, false
	}
	inode, err := strconv.ParseUint(inner, 10, 64)
	if err != nil || inode == 0 {
		return 0, false
	}
	return inode, true
}
