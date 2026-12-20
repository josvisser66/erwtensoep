package fs

import (
	"container/list"
	"encoding/json"
	"maps"
	"path"
	"sync"
)

// One query or snapshot traversal owns the cache. Never let an old cache
// mask corruption in a later verify, or share decoded data between repositories.
type cacheItem struct {
	key  string
	data []byte
}
type segmentCache struct {
	mu           sync.Mutex
	bytes, limit int64
	order        list.List
	items        map[string]*list.Element
}

func newCache(o *Options) *segmentCache {
	limit := o.CacheBytes
	if limit == 0 {
		limit = 32 << 20
	}
	return &segmentCache{limit: limit, items: make(map[string]*list.Element)}
}
func (c *segmentCache) lookup(key string) []byte {
	if c == nil {
		return nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if e := c.items[key]; e != nil {
		c.order.MoveToFront(e)
		return e.Value.(cacheItem).data
	}
	return nil
}
func (c *segmentCache) put(key string, data []byte) {
	if c == nil || int64(len(data)) > c.limit {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.items[key] != nil {
		return
	}
	for c.bytes+int64(len(data)) > c.limit {
		old := c.order.Back()
		item := c.order.Remove(old).(cacheItem)
		c.bytes -= int64(len(item.data))
		delete(c.items, item.key)
	}
	c.items[key] = c.order.PushFront(cacheItem{key, data})
	c.bytes += int64(len(data))
}

func viewID(slots map[string]string) string {
	data, _ := json.Marshal(slots)
	return indexDigest(data)
}

// Append-only merges mark entry changes at addEntry and derive new
// descriptor slots from the detached maps. Deletions have an explicit plan.
// Unknown mutation types retain full encoding as a safe fallback.
func (sb *Superblock) changedSlots() map[string]bool {
	tx := sb.tx
	if tx == nil || !tx.live.readFromDisk {
		return nil
	}
	changed := make(map[string]bool)
	switch {
	case tx.removal != nil:
		for p := range tx.removal.paths {
			changed[slot("entries", p)] = true
		}
		for id, n := range tx.removal.blocks {
			if n == 0 {
				changed[slot("blocks", id)] = true
			}
		}
		for id, n := range tx.removal.blobs {
			if n == 0 {
				changed[slot("blobs", id)] = true
			}
		}
	case tx.copiedVersions != nil:
		for p := range tx.copiedVersions {
			changed[slot("entries", p)] = true
		}
		for id := range sb.Blocks {
			if tx.live.Blocks[id] == nil {
				changed[slot("blocks", id)] = true
			}
		}
		for id := range sb.Blobs {
			if tx.live.Blobs[id] == nil {
				changed[slot("blobs", id)] = true
			}
		}
	default:
		return nil
	}
	return changed
}

// Directory hints map each ancestor to the entry partitions that contain
// descendants. Older manifests without hints fall back to a full entry scan.
func (sb *Superblock) directoryHints() map[string]uint16 {
	if sb.tx != nil && sb.tx.catalogOnly {
		return sb.directories
	}
	d := make(map[string]uint16)
	plan := sb.pendingRemoval()
	for name, v := range sb.Entries {
		if _, keep := plan.entryRecord(name, v); !keep {
			continue
		}
		bit := uint16(1) << partition(name)
		for dir := path.Dir(name); dir != "." && dir != "/"; dir = path.Dir(dir) {
			d[dir] |= bit
			// Hints are optional. Bound catalog growth on deeply nested or
			// high-cardinality trees and fall back to complete segment scans.
			if len(d) > 16384 {
				return nil
			}
		}
	}
	return d
}
func (sb *Superblock) reuseClean(next map[string]string) {
	if sb.changed == nil {
		return
	}
	maps.Copy(next, sb.segments)
	delete(next, snapshotSlot)
	for name := range sb.changed {
		delete(next, name)
	}
}
