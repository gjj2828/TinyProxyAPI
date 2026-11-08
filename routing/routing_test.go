package routing

import (
	"sync"
	"testing"
)

// TestRegistryNextCyclesInOrder 验证连续调用严格按配置列表顺序轮询并循环。
func TestRegistryNextCyclesInOrder(t *testing.T) {
	r := NewRegistry()
	key := Key{Protocol: "openai", Source: SourceGeneric, Model: "m"}
	list := []string{"A", "B", "C"}
	for _, want := range []string{"A", "B", "C", "A"} {
		got, ok := r.Next(key, 1, list)
		if !ok {
			t.Fatalf("Next ok = false, want true")
		}
		if got != want {
			t.Fatalf("Next = %q, want %q", got, want)
		}
	}
}

// TestRegistrySeparatesProtocolSourceAndModel 验证协议、来源、模型任一不同的键
// 各自独立轮询，且通用与专用来源都从各自列表第一个开始。
func TestRegistrySeparatesProtocolSourceAndModel(t *testing.T) {
	r := NewRegistry()
	keys := []Key{
		{Protocol: "openai", Source: SourceGeneric, Model: "m"},
		{Protocol: "openai", Source: SourceProtocol, Model: "m"},
		{Protocol: "openai", Source: SourceGeneric, Model: "m2"},
		{Protocol: "anthropic", Source: SourceProtocol, Model: "m"},
	}
	lists := [][]string{
		{"G1", "G2"},
		{"P1", "P2"},
		{"M1", "M2"},
		{"A1", "A2"},
	}
	for i, key := range keys {
		for j, want := range lists[i] {
			got, ok := r.Next(key, 1, lists[i])
			if !ok {
				t.Fatalf("keys[%d] 第 %d 次: ok = false, want true", i, j)
			}
			if got != want {
				t.Fatalf("keys[%d] 第 %d 次 = %q, want %q", i, j, got, want)
			}
		}
	}
}

// TestRegistryKeepsPositionWhenListUnchanged 验证同一键、同一 revision、相同列表
// 再次调用时，从上次位置的下一个继续。
func TestRegistryKeepsPositionWhenListUnchanged(t *testing.T) {
	r := NewRegistry()
	key := Key{Protocol: "openai", Source: SourceGeneric, Model: "m"}
	list := []string{"A", "B", "C"}
	for _, want := range []string{"A", "B"} {
		got, ok := r.Next(key, 1, list)
		if !ok {
			t.Fatalf("Next ok = false, want true")
		}
		if got != want {
			t.Fatalf("Next = %q, want %q", got, want)
		}
	}
	// 相同参数再次调用，应从下一个位置 C 继续
	got, ok := r.Next(key, 1, list)
	if !ok {
		t.Fatalf("Next ok = false, want true")
	}
	if got != "C" {
		t.Fatalf("Next = %q, want %q", got, "C")
	}
}

// TestRegistryResetsWhenListChanges 验证列表变为 ["X", "Y"] 后第一次调用必须返回 X。
func TestRegistryResetsWhenListChanges(t *testing.T) {
	r := NewRegistry()
	key := Key{Protocol: "openai", Source: SourceGeneric, Model: "m"}
	for _, want := range []string{"A", "B"} {
		got, ok := r.Next(key, 1, []string{"A", "B", "C"})
		if !ok {
			t.Fatalf("Next ok = false, want true")
		}
		if got != want {
			t.Fatalf("Next = %q, want %q", got, want)
		}
	}
	// 列表变化后，第一次必须返回新列表第一个元素
	got, ok := r.Next(key, 1, []string{"X", "Y"})
	if !ok {
		t.Fatalf("Next ok = false, want true")
	}
	if got != "X" {
		t.Fatalf("Next = %q, want %q", got, "X")
	}
}

// TestRegistryDefaultSourceDoesNotCreateState 验证 SourceDefault 直接返回唯一候选，
// 且不在注册表内创建任何轮询状态。
func TestRegistryDefaultSourceDoesNotCreateState(t *testing.T) {
	r := NewRegistry()
	key := Key{Protocol: "openai", Source: SourceDefault, Model: "m"}
	got, ok := r.Next(key, 1, []string{"only"})
	if !ok {
		t.Fatalf("Next ok = false, want true")
	}
	if got != "only" {
		t.Fatalf("Next = %q, want %q", got, "only")
	}
	if len(r.states) != 0 {
		t.Fatalf("len(r.states) = %d, want 0", len(r.states))
	}
}

// TestRegistryEmptyListReturnsFalse 验证空候选列表时 Next 返回 ("", false)，
// 且不在注册表内创建任何轮询状态。
func TestRegistryEmptyListReturnsFalse(t *testing.T) {
	r := NewRegistry()
	key := Key{Protocol: "openai", Source: SourceGeneric, Model: "m"}
	got, ok := r.Next(key, 1, []string{})
	if ok {
		t.Fatalf("Next ok = true, want false（空候选列表）")
	}
	if got != "" {
		t.Fatalf("Next = %q, want 空字符串", got)
	}
	if len(r.states) != 0 {
		t.Fatalf("len(r.states) = %d, want 0", len(r.states))
	}
}

// TestRegistryRevisionPreservesPositionWhenListUnchanged 验证 revision 增加但列表
// 相同时保留轮询位置。
func TestRegistryRevisionPreservesPositionWhenListUnchanged(t *testing.T) {
	r := NewRegistry()
	key := Key{Protocol: "openai", Source: SourceGeneric, Model: "m"}
	list := []string{"A", "B", "C"}
	for _, want := range []string{"A", "B"} {
		got, ok := r.Next(key, 1, list)
		if !ok {
			t.Fatalf("Next ok = false, want true")
		}
		if got != want {
			t.Fatalf("Next = %q, want %q", got, want)
		}
	}
	// revision 提升到 2 但列表未变：保留位置，从 C 继续
	got, ok := r.Next(key, 2, list)
	if !ok {
		t.Fatalf("Next ok = false, want true")
	}
	if got != "C" {
		t.Fatalf("Next = %q, want %q", got, "C")
	}
}

// TestRegistryRevisionResetsWhenListChanges 验证 revision 增加且列表变化时，
// 返回新列表第一个元素。
func TestRegistryRevisionResetsWhenListChanges(t *testing.T) {
	r := NewRegistry()
	key := Key{Protocol: "openai", Source: SourceGeneric, Model: "m"}
	for _, want := range []string{"A", "B"} {
		got, ok := r.Next(key, 1, []string{"A", "B", "C"})
		if !ok {
			t.Fatalf("Next ok = false, want true")
		}
		if got != want {
			t.Fatalf("Next = %q, want %q", got, want)
		}
	}
	// revision 提升且列表变化：必须返回新列表第一个元素
	got, ok := r.Next(key, 2, []string{"X", "Y", "Z"})
	if !ok {
		t.Fatalf("Next ok = false, want true")
	}
	if got != "X" {
		t.Fatalf("Next = %q, want %q", got, "X")
	}
}

// TestRegistryStaleRevisionDoesNotMutateCurrentState 验证 revision 1 的旧请求在
// revision 2 已被使用后到达时，不得改变 revision 2 的状态：旧请求返回自己旧列表
// 的第一个元素，随后 revision 2 的下一位置仍按新列表推进。
func TestRegistryStaleRevisionDoesNotMutateCurrentState(t *testing.T) {
	r := NewRegistry()
	key := Key{Protocol: "openai", Source: SourceGeneric, Model: "m"}
	oldList := []string{"A", "B", "C"}
	newList := []string{"X", "Y"}
	if got, _ := r.Next(key, 1, oldList); got != "A" {
		t.Fatalf("Next(rev1) = %q, want %q", got, "A")
	}
	// rev2 生效且已被使用两次
	if got, _ := r.Next(key, 2, newList); got != "X" {
		t.Fatalf("Next(rev2) = %q, want %q", got, "X")
	}
	if got, _ := r.Next(key, 2, newList); got != "Y" {
		t.Fatalf("Next(rev2) = %q, want %q", got, "Y")
	}
	// rev1 的旧请求迟到：返回自己旧列表第一个元素，不改变 rev2 状态
	got, ok := r.Next(key, 1, oldList)
	if !ok {
		t.Fatalf("Next(rev1 旧请求) ok = false, want true")
	}
	if got != "A" {
		t.Fatalf("Next(rev1 旧请求) = %q, want %q", got, "A")
	}
	// rev2 的下一位置仍按新列表推进
	if got, _ := r.Next(key, 2, newList); got != "X" {
		t.Fatalf("Next(rev2 继续) = %q, want %q", got, "X")
	}
}

// TestRegistryStaleRevisionSameListDoesNotAdvance 验证候选列表跨 reload 保持不变时，
// 旧 revision 的迟到在途请求也不得推进共享位置：它返回调用方（旧）列表的
// 第一个元素且不写状态，新 revision 的下一请求仍按原位置继续。
func TestRegistryStaleRevisionSameListDoesNotAdvance(t *testing.T) {
	r := NewRegistry()
	key := Key{Protocol: "openai", Source: SourceGeneric, Model: "m"}
	list := []string{"A", "B"}

	// revision 2 生效：建立状态并推进一次（下一位置 = B）
	if got, _ := r.Next(key, 2, list); got != "A" {
		t.Fatalf("Next(rev2) = %q, want %q", got, "A")
	}
	// 旧 revision 1 的请求迟到（列表未变）：返回调用方列表第一个元素，不写状态
	got, ok := r.Next(key, 1, list)
	if !ok {
		t.Fatalf("Next(旧 rev1) ok = false, want true")
	}
	if got != "A" {
		t.Fatalf("Next(旧 rev1) = %q, want %q（调用方列表第一个元素）", got, "A")
	}
	// revision 2 的下一请求仍按原位置推进：B
	if got, _ := r.Next(key, 2, list); got != "B" {
		t.Fatalf("Next(rev2 后续) = %q, want %q（旧调用不得推进位置）", got, "B")
	}
}

// TestRegistryConcurrentNextAssignsUniquePositions 验证 100 个 goroutine 并发调用
// 不丢更新、不重号：三元素列表 100 次调用后每个元素出现次数差不超过 1，总数为 100。
func TestRegistryConcurrentNextAssignsUniquePositions(t *testing.T) {
	r := NewRegistry()
	key := Key{Protocol: "openai", Source: SourceGeneric, Model: "m"}
	list := []string{"A", "B", "C"}
	const total = 100
	results := make(chan string, total)
	var wg sync.WaitGroup
	for i := 0; i < total; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, ok := r.Next(key, 1, list)
			if !ok {
				t.Errorf("Next ok = false, want true")
				return
			}
			results <- got
		}()
	}
	wg.Wait()
	close(results)

	counts := make(map[string]int)
	for got := range results {
		counts[got]++
	}
	// 总数必须为 100
	sum := 0
	lo, hi := 0, 0
	first := true
	for _, c := range counts {
		sum += c
		if first {
			lo, hi = c, c
			first = false
		}
		if c < lo {
			lo = c
		}
		if c > hi {
			hi = c
		}
	}
	if sum != total {
		t.Fatalf("结果总数 = %d, want %d (counts = %v)", sum, total, counts)
	}
	if hi-lo > 1 {
		t.Fatalf("各元素出现次数差 = %d (counts = %v), want <= 1", hi-lo, counts)
	}
}
