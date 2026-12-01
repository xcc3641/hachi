package kit

import (
	"fmt"
	"testing"

	"github.com/xcc3641/hachi/console/internal/style"
)

func TestUserIdenticonDeterministic(t *testing.T) {
	ids := []string{
		"",
		"u_0001",
		"550e8400-e29b-41d4-a716-446655440000",
		"user@example.com",
		"用户-42",
	}
	for _, id := range ids {
		a := UserIdenticon(id)
		b := UserIdenticon(id)
		if a.ColorIndex != b.ColorIndex || a.Color != b.Color || a.Cells != b.Cells {
			t.Fatalf("UserIdenticon(%q) not deterministic: %+v vs %+v", id, a, b)
		}
		if a.ColorIndex < 0 || a.ColorIndex >= len(style.IdenticonColors) {
			t.Fatalf("UserIdenticon(%q) color index out of range: %d", id, a.ColorIndex)
		}
	}
}

func TestUserIdenticonSymmetricAndBalanced(t *testing.T) {
	for i := range 500 {
		id := fmt.Sprintf("user-%d", i)
		ic := UserIdenticon(id)
		filled := 0
		for r := range IdenticonGrid {
			for c := range IdenticonGrid {
				if ic.Cells[r][c] != ic.Cells[r][IdenticonGrid-1-c] {
					t.Fatalf("%q row %d not symmetric: %v", id, r, ic.Cells[r])
				}
				if ic.Cells[r][c] {
					filled++
				}
			}
		}
		if filled < 4 || filled > 21 {
			t.Fatalf("%q filled cells = %d, want in [4, 21]", id, filled)
		}
	}
}

func TestUserIdenticonVariety(t *testing.T) {
	const total = 200
	patterns := make(map[[IdenticonGrid][IdenticonGrid]bool]struct{}, total)
	colors := make(map[int]struct{}, len(style.IdenticonColors))
	for i := range total {
		ic := UserIdenticon(fmt.Sprintf("u_%06d", i))
		patterns[ic.Cells] = struct{}{}
		colors[ic.ColorIndex] = struct{}{}
	}
	if len(patterns) < total*95/100 {
		t.Errorf("pattern diversity too low: %d unique out of %d", len(patterns), total)
	}
	if len(colors) < 8 {
		t.Errorf("color diversity too low: %d distinct colors out of %d", len(colors), len(style.IdenticonColors))
	}

	// Neighboring ids should differ.
	a, b := UserIdenticon("u_1"), UserIdenticon("u_2")
	if a.Cells == b.Cells && a.ColorIndex == b.ColorIndex {
		t.Error("neighboring ids u_1 and u_2 produced identical identicons")
	}
}
