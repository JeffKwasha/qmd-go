package store

import (
	"fmt"
	"runtime"
	"testing"
	"time"
)

func seedBenchCorpus(b *testing.B, docs, embedded int) *Store {
	b.Helper()
	s, err := NewStore(b.TempDir() + "/bench.sqlite")
	if err != nil {
		b.Fatal(err)
	}
	if err := s.EnsureEmbeddingBlobTable(); err != nil {
		b.Fatal(err)
	}
	now := time.Now()
	w, err := s.BeginWriter()
	if err != nil {
		b.Fatal(err)
	}
	for i := 0; i < docs; i++ {
		body := fmt.Sprintf("document body %07d with some words", i)
		hash := HashContent(body)
		if err := w.InsertContent(hash, body, now); err != nil {
			b.Fatal(err)
		}
		col := "c1"
		if i%2 == 1 {
			col = "c2"
		}
		if err := w.InsertDocument(col, fmt.Sprintf("d%07d.md", i), body, hash, now, now); err != nil {
			b.Fatal(err)
		}
		if i < embedded {
			vec := []float32{float32(i%7 + 1), float32(i%5 + 1)}
			if err := w.ReplaceEmbeddings(hash, []EmbeddedChunk{{Pos: 0, Vec: vec}}, "m", now); err != nil {
				b.Fatal(err)
			}
		}
	}
	if err := w.Commit(); err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { _ = s.Close() })
	return s
}

func BenchmarkSearchVectorsBrute(b *testing.B) {
	for _, n := range []int{1000, 10000, 100000} {
		for _, shape := range []string{"dense", "sparse", "filtered"} {
			embedded := n
			if shape == "sparse" {
				embedded = n / 20
				if embedded < 1 {
					embedded = 1
				}
			}
			b.Run(fmt.Sprintf("n=%d/%s", n, shape), func(b *testing.B) {
				s := seedBenchCorpus(b, n, embedded)
				collection := ""
				if shape == "filtered" {
					collection = "c1"
				}
				query := []float32{1, 1}
				runtime.GC()
				var before, after runtime.MemStats
				runtime.ReadMemStats(&before)
				b.ReportAllocs()
				b.ResetTimer()
				for i := 0; i < b.N; i++ {
					if _, err := s.SearchVectorsBrute(query, 10, collection); err != nil {
						b.Fatal(err)
					}
				}
				b.StopTimer()
				runtime.GC()
				runtime.ReadMemStats(&after)
				b.ReportMetric(float64(int64(after.HeapAlloc)-int64(before.HeapAlloc)), "retainedB")
			})
		}
	}
}
