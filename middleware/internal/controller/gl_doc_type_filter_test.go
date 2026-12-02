package controller

import (
	"reflect"
	"testing"
)

func TestGLRequestedTypes(t *testing.T) {
	allowed := []string{"KR", "RE", "SA"}
	got, err := glRequestedTypes(allowed, "", "ditarik dari SAP")
	if err != nil || !reflect.DeepEqual(got, allowed) {
		t.Fatalf("kosong = semua allowed, got %v %v", got, err)
	}
	got, err = glRequestedTypes(allowed, " kr, RE ,kr", "ditarik dari SAP")
	if err != nil || !reflect.DeepEqual(got, []string{"KR", "RE"}) {
		t.Fatalf("normalisasi/dedupe, got %v %v", got, err)
	}
	if _, err = glRequestedTypes(allowed, "KR,ZZ", "ditarik dari SAP"); err == nil {
		t.Fatal("kode tidak terdaftar harus ditolak")
	}
	if _, err = glRequestedTypes([]string{}, "KR", "ditarik dari SAP"); err == nil {
		t.Fatal("tanpa tipe aktif harus ditolak")
	}
}
