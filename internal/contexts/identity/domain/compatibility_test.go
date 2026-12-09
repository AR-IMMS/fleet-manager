package domain

import "testing"

func TestComponentInventoryCheck(t *testing.T) {
	redis := ComponentRef{Kind: "receiver", Type: "redis"}
	wrongKind := ComponentRef{Kind: "processor", Type: "redis"}
	inv := ComponentInventory{Items: []ComponentRef{redis}}
	if inv.Check([]ComponentRef{redis}).Compatible {
		t.Fatal("incomplete inventory accepted")
	}
	inv.Complete = true
	if !inv.Check([]ComponentRef{redis}).Compatible {
		t.Fatal("known component rejected")
	}
	result := inv.Check([]ComponentRef{wrongKind})
	if result.Compatible || len(result.Missing) != 1 || result.Missing[0] != wrongKind {
		t.Fatalf("wrong component kind accepted: %+v", result)
	}
}
