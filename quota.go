package sandbox

import (
	"io"
	"io/fs"
	"math"
	"sync"

	wsys "github.com/tetratelabs/wazero/experimental/sys"
	"github.com/tetratelabs/wazero/sys"
)

// workspaceQuotaError is reported as ERANGE to WASI. wazero's filesystem
// interface doesn't expose ENOSPC or EDQUOT.
const workspaceQuotaError = wsys.ERANGE

type quotaFS struct {
	wsys.FS
	mu                  sync.Mutex
	maxBytes, maxInodes int64
	usedBytes           int64
	nodes               map[sys.Inode]*quotaNode
	failed              bool
	exceeded            bool
}

type quotaNode struct {
	size    int64
	refs    int
	removed bool
}

func newQuotaFS(backing wsys.FS, maxBytes, maxInodes int64) *quotaFS {
	return &quotaFS{FS: backing, maxBytes: maxBytes, maxInodes: maxInodes, nodes: make(map[sys.Inode]*quotaNode)}
}

func (q *quotaFS) allowInode() wsys.Errno {
	if q.maxInodes > 0 && int64(len(q.nodes)) >= q.maxInodes {
		q.exceeded = true
		return workspaceQuotaError
	}
	return 0
}

func (q *quotaFS) account(stat sys.Stat_t, created bool) (*quotaNode, wsys.Errno) {
	if stat.Ino == 0 {
		q.failed = true
		return nil, wsys.EIO
	}
	node := q.nodes[stat.Ino]
	if node == nil {
		if !created {
			q.failed = true
			return nil, wsys.EIO
		}
		node = &quotaNode{}
		q.nodes[stat.Ino] = node
	}
	if stat.Mode.IsRegular() {
		q.usedBytes += stat.Size - node.size
		node.size = stat.Size
	}
	return node, 0
}

func (q *quotaFS) OpenFile(name string, flag wsys.Oflag, perm fs.FileMode) (wsys.File, wsys.Errno) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.failed {
		return nil, wsys.EIO
	}
	name, errno := workspacePath(name)
	if errno != 0 {
		return nil, errno
	}
	// The workspace root already exists and is excluded from the quota.
	if name == "." {
		return q.FS.OpenFile(name, flag, perm)
	}

	_, errno = q.FS.Lstat(name)
	create := errno == wsys.ENOENT && flag&wsys.O_CREAT != 0
	if errno != 0 && !create {
		return nil, errno
	}
	if create {
		if errno := q.allowInode(); errno != 0 {
			return nil, errno
		}
	}
	f, errno := q.FS.OpenFile(name, flag, perm)
	if errno != 0 {
		return nil, errno
	}
	stat, errno := f.Stat()
	if errno != 0 {
		q.failed = true
		f.Close()
		return nil, errno
	}
	node, errno := q.account(stat, create)
	if errno != 0 {
		f.Close()
		return nil, errno
	}
	node.refs++
	return &quotaFile{File: f, quota: q, inode: stat.Ino, node: node}, 0
}

func (q *quotaFS) Mkdir(name string, perm fs.FileMode) wsys.Errno {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.failed {
		return wsys.EIO
	}
	if _, errno := q.FS.Lstat(name); errno != wsys.ENOENT {
		if errno == 0 {
			return wsys.EEXIST
		}
		return errno
	}
	if errno := q.allowInode(); errno != 0 {
		return errno
	}
	if errno := q.FS.Mkdir(name, perm); errno != 0 {
		return errno
	}
	stat, errno := q.FS.Lstat(name)
	if errno != 0 {
		q.failed = true
		return errno
	}
	_, errno = q.account(stat, true)
	return errno
}

func (q *quotaFS) remove(name string, remove func(string) wsys.Errno) wsys.Errno {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.failed {
		return wsys.EIO
	}
	name, errno := workspacePath(name)
	if errno != 0 || name == "." {
		return wsys.EACCES
	}
	stat, errno := q.FS.Lstat(name)
	if errno != 0 {
		return errno
	}
	if errno := remove(name); errno != 0 {
		return errno
	}
	q.detach(stat.Ino)
	return 0
}

func (q *quotaFS) Unlink(name string) wsys.Errno {
	return q.remove(name, q.FS.Unlink)
}

func (q *quotaFS) Rmdir(name string) wsys.Errno {
	return q.remove(name, q.FS.Rmdir)
}

func (q *quotaFS) Rename(from, to string) wsys.Errno {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.failed {
		return wsys.EIO
	}
	from, fromErr := workspacePath(from)
	to, toErr := workspacePath(to)
	if fromErr != 0 || toErr != 0 || from == "." || to == "." {
		return wsys.EACCES
	}
	source, errno := q.FS.Lstat(from)
	if errno != 0 {
		return errno
	}
	target, errno := q.FS.Lstat(to)
	if errno != 0 && errno != wsys.ENOENT {
		return errno
	}
	replaces := errno == 0 && source.Ino != target.Ino
	if errno := q.FS.Rename(from, to); errno != 0 {
		return errno
	}
	if replaces {
		q.detach(target.Ino)
	}
	return 0
}

func (q *quotaFS) detach(inode sys.Inode) {
	node := q.nodes[inode]
	if node == nil {
		q.failed = true
		return
	}
	node.removed = true
	q.release(inode, node)
}

func (q *quotaFS) release(inode sys.Inode, node *quotaNode) {
	if node.removed && node.refs == 0 {
		q.usedBytes -= node.size
		delete(q.nodes, inode)
	}
}

type quotaFile struct {
	wsys.File
	quota  *quotaFS
	inode  sys.Inode
	node   *quotaNode
	closed bool
}

// The backing runtime implements SetAppend by reopening a pathname. The
// current descriptor must remain attached to its original inode.
func (f *quotaFile) SetAppend(appendMode bool) wsys.Errno {
	if f.IsAppend() != appendMode {
		return wsys.ENOSYS
	}
	return 0
}

func (f *quotaFile) allowSize(size int64) wsys.Errno {
	if f.closed {
		return wsys.EBADF
	}
	q := f.quota
	if q.failed {
		return wsys.EIO
	}
	growth := max(0, size-f.node.size)
	if growth > math.MaxInt64-q.usedBytes || q.maxBytes > 0 && growth > q.maxBytes-q.usedBytes {
		q.exceeded = true
		return workspaceQuotaError
	}
	return 0
}

func (f *quotaFile) refresh(operationErr wsys.Errno) wsys.Errno {
	stat, errno := f.File.Stat()
	if errno == 0 {
		_, errno = f.quota.account(stat, false)
	} else {
		f.quota.failed = true
	}
	if operationErr != 0 {
		return operationErr
	}
	return errno
}

func (f *quotaFile) Write(data []byte) (int, wsys.Errno) {
	f.quota.mu.Lock()
	defer f.quota.mu.Unlock()
	offset := f.node.size
	if !f.IsAppend() {
		pos, errno := f.File.Seek(0, io.SeekCurrent)
		if errno != 0 {
			return 0, errno
		}
		offset = pos
	}
	return f.writeAt(data, offset, f.File.Write)
}

func (f *quotaFile) Pwrite(data []byte, offset int64) (int, wsys.Errno) {
	f.quota.mu.Lock()
	defer f.quota.mu.Unlock()
	if offset < 0 {
		return 0, wsys.EINVAL
	}
	accountOffset := offset
	if f.IsAppend() {
		// Account for platforms where a positioned append still grows EOF.
		accountOffset = max(offset, f.node.size)
	}
	return f.writeAt(data, accountOffset, func(p []byte) (int, wsys.Errno) {
		return f.File.Pwrite(p, offset)
	})
}

func (f *quotaFile) writeAt(data []byte, offset int64, write func([]byte) (int, wsys.Errno)) (int, wsys.Errno) {
	if offset < 0 || int64(len(data)) > math.MaxInt64-offset {
		return 0, wsys.EINVAL
	}
	if len(data) == 0 {
		return write(data)
	}
	if errno := f.allowSize(offset + int64(len(data))); errno != 0 {
		return 0, errno
	}
	n, errno := write(data)
	return n, f.refresh(errno)
}

func (f *quotaFile) Truncate(size int64) wsys.Errno {
	f.quota.mu.Lock()
	defer f.quota.mu.Unlock()
	if size < 0 {
		return wsys.EINVAL
	}
	if errno := f.allowSize(size); errno != 0 {
		return errno
	}
	return f.refresh(f.File.Truncate(size))
}

func (f *quotaFile) Close() wsys.Errno {
	f.quota.mu.Lock()
	defer f.quota.mu.Unlock()
	if f.closed {
		return 0
	}
	errno := f.File.Close()
	f.closed = true
	f.node.refs--
	f.quota.release(f.inode, f.node)
	return errno
}
