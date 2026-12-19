package wire

import (
	"encoding/json"
	"testing"
)

func TestListMarshalsNilAsEmptyArray(t *testing.T) {
	var nilList []string
	got, err := json.Marshal(List(nilList))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "[]" {
		t.Fatalf("nil list = %s, want []", got)
	}
	got, _ = json.Marshal(List([]int{1, 2}))
	if string(got) != "[1,2]" {
		t.Fatalf("non-empty list = %s, want [1,2]", got)
	}
}
