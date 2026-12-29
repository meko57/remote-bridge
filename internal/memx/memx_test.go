package memx

import (
	"testing"
	"time"
)

func TestTouchSchedulesOneRelease(t *testing.T) {
	for i := 0; i < 100; i++ {
		Touch()
	}
	mu.Lock()
	armed := timer != nil && time.Since(since) < time.Second
	mu.Unlock()
	if !armed {
		t.Fatal("bırakma zamanlanmadı")
	}
	keep := make([]byte, 1<<20)
	keep[12345] = 7
	release()
	if keep[12345] != 7 { // trimming the working set must never lose data
		t.Fatal("bellek içeriği değişti")
	}
	mu.Lock()
	defer mu.Unlock()
	if timer != nil {
		t.Fatal("bırakmadan sonra zamanlayıcı kaldı")
	}
}
