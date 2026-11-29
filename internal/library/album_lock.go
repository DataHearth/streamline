package library

import "sync"

// KeyedMutex is one mutex per id, kept only while someone holds or waits for
// it. The zero value is ready to use.
type KeyedMutex struct {
	mu    sync.Mutex
	locks map[uint32]*keyedLock
}

type keyedLock struct {
	sync.Mutex
	// users counts the holder and the waiters, under KeyedMutex.mu.
	users int
}

// Lock takes id's mutex and returns its release, which is safe to call more
// than once. It is not reentrant, and k.mu is never held while waiting for an
// id, so two callers can only block each other by each holding one id and
// asking for the other's.
func (k *KeyedMutex) Lock(id uint32) (unlock func()) {
	k.mu.Lock()
	if k.locks == nil {
		k.locks = map[uint32]*keyedLock{}
	}
	l, ok := k.locks[id]
	if !ok {
		l = &keyedLock{}
		k.locks[id] = l
	}
	l.users++
	k.mu.Unlock()

	l.Lock()
	var once sync.Once
	return func() {
		once.Do(func() {
			l.Unlock()
			k.mu.Lock()
			if l.users--; l.users == 0 {
				delete(k.locks, id)
			}
			k.mu.Unlock()
		})
	}
}

// albumLocks serializes the changes to one music album's files across the
// process: the tag writer's copy-and-rename, the album importer's transfers
// and replacements, the renamer's moves and the deletes. Without it a tag
// write that copied a file before an upgrade, a rename or a delete would
// rename its copy over the path afterwards, putting the old bytes back where
// the upgrade had landed, or a deleted file back on disk with no row.
var albumLocks KeyedMutex

// LockAlbumFiles takes the album's file lock and returns its release. It is
// not reentrant: a holder never calls anything that takes it again (the
// importer releases it before it asks the tag writer to tag the album). A
// caller holding several takes them in ascending id order.
func LockAlbumFiles(albumID uint32) (unlock func()) {
	return albumLocks.Lock(albumID)
}
