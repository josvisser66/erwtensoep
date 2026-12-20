package main

import (
	"fmt"
	"runtime"
	"testing"

	"josvisser.nl/erwtensoep/internal/fs"
)

func BenchmarkArchiveBrowser(b *testing.B) {
	sb := &fs.Superblock{Entries: make(map[string]fs.Versions)}
	for i := range 50000 {
		name := fmt.Sprintf("project-%03d/subdir-%04d/file-%05d", i%100, i%1000, i)
		sb.Entries[name] = fs.Versions{"v": &fs.RegularFile{Path: name}}
	}
	b.ReportAllocs()
	b.ResetTimer()
	for range b.N {
		nodes := archiveTree(sb)
		runtime.KeepAlive(nodes)
	}
}
