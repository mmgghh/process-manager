package sockets

import (
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/mmgghh/process-manager/internal/model"
	"github.com/mmgghh/process-manager/internal/procfs"
)

func ownerStatLine(pid int, start uint64) []byte {
	toks := []any{
		"S", 1, pid, pid, 0, -1, 4194304,
		0, 0, 0, 0, 10, 5, 0, 0, 20, 0, 1, 0, start, 1000000, 10, "18446744073709551615",
	}
	out := fmt.Sprintf("%d (owner%d) ", pid, pid)
	for i, tok := range toks {
		if i > 0 {
			out += " "
		}
		out += fmt.Sprint(tok)
	}
	return []byte(out + "\n")
}

func writeOwnerFile(t *testing.T, root, rel string, data []byte) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func addOwnerFD(t *testing.T, root string, pid int, fd int, target string) {
	t.Helper()
	dir := filepath.Join(root, fmt.Sprintf("%d", pid), "fd")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, fmt.Sprintf("%d", fd))); err != nil {
		t.Fatal(err)
	}
}

func TestSharedAndUnownedSocketsRemain(t *testing.T) {
	root := t.TempDir()
	writeOwnerFile(t, root, "sys/kernel/random/boot_id", []byte("boot-owner\n"))
	for _, p := range []struct {
		pid   int
		start uint64
	}{{111, 500}, {222, 600}, {444, 700}, {555, 800}} {
		writeOwnerFile(t, root, fmt.Sprintf("%d/stat", p.pid), ownerStatLine(p.pid, p.start))
	}
	addOwnerFD(t, root, 111, 3, "socket:[100]")
	addOwnerFD(t, root, 111, 4, "socket:[999]") // not in snapshot
	addOwnerFD(t, root, 222, 5, "socket:[100]")
	addOwnerFD(t, root, 444, 6, "socket:[300]")
	addOwnerFD(t, root, 555, 7, "socket:[bad]")
	addOwnerFD(t, root, 555, 8, "/dev/null")
	// A process whose fd path is unreadable (regular file, not directory) is skipped.
	writeOwnerFile(t, root, "333/fd", []byte("not a directory"))
	writeOwnerFile(t, root, "333/stat", ownerStatLine(333, 900))
	writeOwnerFile(t, root, "not-a-pid/stat", ownerStatLine(999, 1))

	sharedID := model.SocketID{
		NetNSInode: 1, Family: model.AddressFamilyIPv4, Transport: model.TransportTCP,
		Local: netip.MustParseAddrPort("127.0.0.1:8080"), Inode: 100, Cookie: 1,
	}
	unownedID := sharedID
	unownedID.Local = netip.MustParseAddrPort("127.0.0.1:8081")
	unownedID.Inode = 200
	singleID := sharedID
	singleID.Local = netip.MustParseAddrPort("127.0.0.1:8082")
	singleID.Inode = 300
	snap := model.SocketSnapshot{
		State:      model.Measured,
		NetNSInode: 1,
		Sockets: []model.Socket{
			{ID: sharedID, State: model.SocketListen, UID: 1000},
			{ID: unownedID, State: model.SocketListen, UID: 1000},
			{ID: singleID, State: model.SocketListen, UID: 1000},
		},
	}

	owners := Owners(procfs.Root(root), snap, OwnerFilter{})
	wantShared := []model.ProcessID{
		{BootID: "boot-owner", PID: 111, StartTicks: 500},
		{BootID: "boot-owner", PID: 222, StartTicks: 600},
	}
	if got := owners[sharedID]; !reflect.DeepEqual(got, wantShared) {
		t.Errorf("shared owners = %+v, want %+v", got, wantShared)
	}
	wantSingle := []model.ProcessID{{BootID: "boot-owner", PID: 444, StartTicks: 700}}
	if got := owners[singleID]; !reflect.DeepEqual(got, wantSingle) {
		t.Errorf("single owners = %+v, want %+v", got, wantSingle)
	}
	if _, ok := owners[unownedID]; ok {
		t.Error("unowned socket got an owner entry")
	}
	if len(snap.Sockets) != 3 {
		t.Errorf("snapshot rows changed during ownership scan: %d", len(snap.Sockets))
	}

	filtered := Owners(procfs.Root(root), snap, OwnerFilter{PID: 111})
	if got := filtered[sharedID]; !reflect.DeepEqual(got, []model.ProcessID{wantShared[0]}) {
		t.Errorf("filtered shared owners = %+v, want only PID 111", got)
	}
	if _, ok := filtered[singleID]; ok {
		t.Error("PID filter included unrelated owner")
	}
	if _, ok := filtered[unownedID]; ok {
		t.Error("PID filter fabricated owner for unowned socket")
	}
}

func TestOwnersSkipsMissingBootID(t *testing.T) {
	root := t.TempDir()
	addOwnerFD(t, root, 111, 3, "socket:[100]")
	writeOwnerFile(t, root, "111/stat", ownerStatLine(111, 500))
	id := model.SocketID{Inode: 100, Local: netip.MustParseAddrPort("127.0.0.1:80")}
	snap := model.SocketSnapshot{State: model.Measured, Sockets: []model.Socket{{ID: id}}}
	owners := Owners(procfs.Root(root), snap, OwnerFilter{})
	if len(owners) != 0 {
		t.Errorf("owners resolved without boot ID: %+v", owners)
	}
}
