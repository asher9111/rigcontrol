package session

// procEntry is one process from a snapshot. created is the creation time in
// any monotonic unit (FILETIME on Windows).
type procEntry struct {
	pid, ppid uint32
	created   uint64
}

// createdBefore keeps the processes created strictly before cutoff (the
// time a snapshot was started). Anything newer may be an unrelated process
// that reused the PID of one that exited after the snapshot.
func createdBefore(procs []procEntry, cutoff uint64) []procEntry {
	out := procs[:0:0]
	for _, p := range procs {
		if p.created < cutoff {
			out = append(out, p)
		}
	}
	return out
}

// descendants returns the processes descended from root (not root itself),
// parents before children. Parent PIDs can be stale: a process whose parent
// exited keeps the old PPID, which may since have been reused. A process is
// accepted as a child only if it was created no earlier than the parent it
// names, so processes older than a reused PID are never adopted.
func descendants(procs []procEntry, root uint32, rootCreated uint64) []procEntry {
	accepted := map[uint32]uint64{root: rootCreated}
	var out []procEntry
	for added := true; added; {
		added = false
		for _, p := range procs {
			if _, seen := accepted[p.pid]; seen {
				continue
			}
			if parentCreated, ok := accepted[p.ppid]; ok && p.created >= parentCreated {
				accepted[p.pid] = p.created
				out = append(out, p)
				added = true
			}
		}
	}
	return out
}
