package sandbox

import (
	"io"
	"testing"

	wsys "github.com/tetratelabs/wazero/experimental/sys"
)

func TestWorkspaceQuotaGrowth(t *testing.T) {
	q := newQuotaFS(writableWorkspace(t.TempDir()), 5, 2)
	f := openQuotaFile(t, q, "first", wsys.O_RDWR|wsys.O_CREAT|wsys.O_APPEND)
	requireQuotaErrno(t, f.Truncate(4), 0)
	n, errno := f.Write([]byte("x"))
	if n != 1 || errno != 0 {
		t.Fatalf("append at limit: %d, %v", n, errno)
	}
	_, errno = f.Write([]byte("x"))
	requireQuotaErrno(t, errno, workspaceQuotaError)
	requireQuotaErrno(t, f.Truncate(6), workspaceQuotaError)
	requireQuotaErrno(t, f.Truncate(0), 0)

	second := openQuotaFile(t, q, "second", wsys.O_RDWR|wsys.O_CREAT)
	_, errno = second.Pwrite([]byte("x"), 5)
	requireQuotaErrno(t, errno, workspaceQuotaError)
	_, errno = second.Pwrite([]byte("x"), 4)
	requireQuotaErrno(t, errno, 0)
	_, errno = second.Seek(4, io.SeekStart)
	requireQuotaErrno(t, errno, 0)
	_, errno = second.Write([]byte("y"))
	requireQuotaErrno(t, errno, 0)
	requireQuotaErrno(t, q.Mkdir("third", 0o700), workspaceQuotaError)
	requireQuotaErrno(t, q.Unlink("first"), 0)
	requireQuotaErrno(t, q.Mkdir("third", 0o700), workspaceQuotaError)
	requireQuotaErrno(t, f.Close(), 0)
	requireQuotaErrno(t, q.Mkdir("third", 0o700), 0)
}

func TestWorkspaceQuotaRenameKeepsOpenDestinationCharged(t *testing.T) {
	q := newQuotaFS(writableWorkspace(t.TempDir()), 4, 2)
	source := openQuotaFile(t, q, "source", wsys.O_RDWR|wsys.O_CREAT)
	target := openQuotaFile(t, q, "target", wsys.O_RDWR|wsys.O_CREAT)
	requireQuotaErrno(t, target.Truncate(4), 0)
	requireQuotaErrno(t, q.Rename("source", "target"), 0)
	requireQuotaErrno(t, source.Truncate(1), workspaceQuotaError)
	requireQuotaErrno(t, q.Mkdir("new", 0o700), workspaceQuotaError)
	requireQuotaErrno(t, target.Close(), 0)
	requireQuotaErrno(t, source.Truncate(4), 0)
	requireQuotaErrno(t, q.Mkdir("new", 0o700), 0)
	requireQuotaErrno(t, q.Rmdir("new"), 0)
	truncated := openQuotaFile(t, q, "target", wsys.O_RDWR|wsys.O_TRUNC)
	requireQuotaErrno(t, truncated.Close(), 0)
	another := openQuotaFile(t, q, "another", wsys.O_RDWR|wsys.O_CREAT)
	requireQuotaErrno(t, another.Truncate(4), 0)
}

func openQuotaFile(t *testing.T, q *quotaFS, name string, flags wsys.Oflag) wsys.File {
	t.Helper()
	f, errno := q.OpenFile(name, flags, 0o600)
	requireQuotaErrno(t, errno, 0)
	t.Cleanup(func() {
		requireQuotaErrno(t, f.Close(), 0)
	})
	return f
}

func requireQuotaErrno(t *testing.T, got, want wsys.Errno) {
	t.Helper()
	if got != want {
		t.Fatalf("errno = %v, want %v", got, want)
	}
}
