package hermes

import (
	"encoding/binary"
	"testing"
)

func png(w, h uint32) []byte {
	b := append([]byte("\x89PNG\r\n\x1a\n"), make([]byte, 16)...)
	binary.BigEndian.PutUint32(b[16:], w)
	binary.BigEndian.PutUint32(b[20:], h)
	return b
}

func TestIsFaceRaster(t *testing.T) {
	if !IsFaceRaster(png(160, 160)) {
		t.Error("160×160 PNG is Desktop's face snapshot")
	}
	for _, b := range [][]byte{png(512, 512), png(160, 120), []byte("\xff\xd8\xff jpeg"), nil} {
		if IsFaceRaster(b) {
			t.Errorf("%q is a picture", b)
		}
	}
}

func TestPlainColor(t *testing.T) {
	for in, want := range map[string]string{
		"hsl(270 68% 58%)":         "hsl(270 68% 58%)",
		" #8b5cf6 ":                "#8b5cf6",
		"rgb(10, 20, 30)":          "rgb(10, 20, 30)",
		"red":                      "",
		"url(x)":                   "",
		"hsl(1 2% 3%); color: red": "",
		"":                         "",
	} {
		if got := plainColor(in); got != want {
			t.Errorf("plainColor(%q) = %q, want %q", in, got, want)
		}
	}
}
