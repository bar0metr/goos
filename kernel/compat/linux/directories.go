package linux

import (
	"goos/internal/limits"
	"goos/kernel/compat/linux/abi"
)

// MaxOpenDirectories bounds the directory descriptions all Linux processes
// hold together. A description keeps the canonical path it was opened by and
// the live VFS object handle for metadata and truncation.
const MaxOpenDirectories = 32

type directorySlot struct {
	owner      uint64
	generation uint32
	size       uint16
	path       [limits.PathMax]byte
	object     uint64
}

var directorySlots [MaxOpenDirectories]directorySlot

func retainDirectoryHeld(familyID uint64, path []byte) (uint64, bool) {
	return retainDirectoryObjectHeld(familyID, path, 0)
}

func retainDirectoryObjectHeld(familyID uint64, path []byte, object uint64) (uint64, bool) {
	guard.Check()
	if familyID == 0 || len(path) == 0 || len(path) > limits.PathMax || path[0] != '/' {
		return 0, false
	}
	for index := range directorySlots {
		slot := &directorySlots[index]
		if slot.owner != 0 {
			continue
		}
		slot.generation++
		if slot.generation == 0 {
			slot.generation = 1
		}
		slot.owner, slot.size, slot.object = familyID, uint16(copy(slot.path[:], path)), object
		return uint64(slot.generation)<<32 | uint64(index+1), true
	}
	return 0, false
}

func directoryPathHeld(familyID uint64, reference uint64) ([]byte, bool) {
	guard.Check()
	slot, found := directory(familyID, reference)
	if !found {
		return nil, false
	}
	return slot.path[:slot.size], true
}

func directoryObjectHeld(familyID uint64, reference uint64) (uint64, bool) {
	guard.Check()
	slot, found := directory(familyID, reference)
	if !found {
		return 0, false
	}
	return slot.object, true
}

func releaseDirectoryHeld(familyID uint64, reference uint64) bool {
	_, found := releaseDirectoryObjectHeld(familyID, reference)
	return found
}

func releaseDirectoryObjectHeld(familyID uint64, reference uint64) (uint64, bool) {
	guard.Check()
	slot, found := directory(familyID, reference)
	if !found {
		return 0, false
	}
	object := slot.object
	slot.owner, slot.size, slot.object = 0, 0, 0
	return object, true
}

// releaseDirectories frees every slot when its family is gone.
func releaseDirectories(familyID uint64) {
	for index := range directorySlots {
		if familyID != 0 && directorySlots[index].owner == familyID {
			directorySlots[index].owner, directorySlots[index].size, directorySlots[index].object = 0, 0, 0
		}
	}
}

// rebaseDirectoriesHeld keeps retained paths naming the live objects after a
// directory moves. A descriptor on a descendant follows the same prefix.
func rebaseDirectoriesHeld(familyID uint64, source, target []byte) {
	if familyID == 0 || len(source) < 2 || len(target) < 2 || source[0] != '/' || target[0] != '/' {
		return
	}
	var moved [limits.PathMax]byte
	for index := range directorySlots {
		slot := &directorySlots[index]
		if slot.owner != familyID {
			continue
		}
		path := slot.path[:slot.size]
		if len(path) < len(source) || !bytesEqual(path[:len(source)], source) ||
			len(path) > len(source) && path[len(source)] != '/' {
			continue
		}
		suffix := path[len(source):]
		if len(target)+len(suffix) > limits.PathMax {
			continue
		}
		size := copy(moved[:], target)
		size += copy(moved[size:], suffix)
		copy(slot.path[:], moved[:size])
		slot.size = uint16(size)
	}
}

func bytesEqual(first, second []byte) bool {
	if len(first) != len(second) {
		return false
	}
	for index := range first {
		if first[index] != second[index] {
			return false
		}
	}
	return true
}

// RebaseDirectories moves every retained directory path at or below source
// under target after a successful rename. Other families and near-prefix
// names such as /ab are unchanged.
func RebaseDirectories(familyID uint64, source, target []byte) {
	tablesLock.Lock()
	rebaseDirectoriesHeld(familyID, source, target)
	tablesLock.Unlock()
}

func directory(familyID uint64, reference uint64) (*directorySlot, bool) {
	index := int(uint32(reference)) - 1
	if familyID == 0 || index < 0 || index >= len(directorySlots) {
		return nil, false
	}
	slot := &directorySlots[index]
	if slot.owner != familyID || slot.generation != uint32(reference>>32) {
		return nil, false
	}
	return slot, true
}

// RetainDirectory records path for one directory description of a family and
// returns the reference the description stores. The reference carries a
// generation, so a stale one cannot name a slot that was reused.
func RetainDirectory(familyID uint64, path []byte) (uint64, bool) {
	tablesLock.Lock()
	result0, result1 := retainDirectoryHeld(familyID, path)
	tablesLock.Unlock()
	return result0, result1
}

// DirectoryPath returns the path behind a reference the family holds. The slice
// aliases the table until the description is released.
func DirectoryPath(familyID uint64, reference uint64) ([]byte, bool) {
	tablesLock.Lock()
	result0, result1 := directoryPathHeld(familyID, reference)
	tablesLock.Unlock()
	return result0, result1
}

// DirectoryObject returns the VFS handle retained with a directory
// description, or zero for a description without one.
func DirectoryObject(familyID uint64, reference uint64) (uint64, bool) {
	tablesLock.Lock()
	result, found := directoryObjectHeld(familyID, reference)
	tablesLock.Unlock()
	return result, found
}

func InstallDirectory(root, familyID uint64, path []byte, intent OpenIntent) (int, abi.Errno) {
	return InstallDirectoryObject(root, familyID, path, intent, 0)
}

// InstallDirectoryObject records path with the live VFS handle of its
// directory. A zero object keeps the path-only form for host fixtures.
func InstallDirectoryObject(root, familyID uint64, path []byte, intent OpenIntent, object uint64) (int, abi.Errno) {
	reference, retained := retainDirectoryObjectHeldWithLock(familyID, path, object)
	if !retained {
		return -1, abi.ENFILE
	}
	description := FileDescription{Kind: FDVFSDirectory, Flags: intent.StatusFlags(), Object: reference}
	fd, errno := AllocateFD(root, description, intent.CloseOnExec)
	if errno != 0 {
		ReleaseDirectory(familyID, reference)
	}
	return fd, errno
}

func retainDirectoryObjectHeldWithLock(familyID uint64, path []byte, object uint64) (uint64, bool) {
	tablesLock.Lock()
	result0, result1 := retainDirectoryObjectHeld(familyID, path, object)
	tablesLock.Unlock()
	return result0, result1
}

func ReleaseDirectory(familyID uint64, reference uint64) bool {
	tablesLock.Lock()
	result := releaseDirectoryHeld(familyID, reference)
	tablesLock.Unlock()
	return result
}

// ReleaseDirectoryObject frees a description and returns its live VFS handle.
func ReleaseDirectoryObject(familyID uint64, reference uint64) (uint64, bool) {
	tablesLock.Lock()
	result0, result1 := releaseDirectoryObjectHeld(familyID, reference)
	tablesLock.Unlock()
	return result0, result1
}
