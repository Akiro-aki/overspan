package vdisplay

import (
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// The Virtual Display Driver's vdd_settings.xml is edited as text, so the
// person's comments and layout survive. Only two things are touched: the
// monitor count is read, and resolutions are added to <resolutions>.

var errModeKnown = errors.New("the mode is already listed")

var (
	countRe = regexp.MustCompile(`<count>\s*(\d+)\s*</count>`)
	resRe   = regexp.MustCompile(`(?s)<resolution>.*?</resolution>`)
	fieldRe = regexp.MustCompile(`<(width|height|refresh_rate)>\s*(\d+)\s*</`)
)

func xmlCount(doc string) (int, bool) {
	m := countRe.FindStringSubmatch(doc)
	if m == nil {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	return n, err == nil
}

// xmlAddResolution adds w×h@refresh to the resolutions, unless it is there.
func xmlAddResolution(doc string, w, h, refresh int) (string, bool) {
	for _, r := range resRe.FindAllString(doc, -1) {
		f := map[string]int{}
		for _, m := range fieldRe.FindAllStringSubmatch(r, -1) {
			f[m[1]], _ = strconv.Atoi(m[2])
		}
		if f["width"] == w && f["height"] == h && (f["refresh_rate"] == refresh || f["refresh_rate"] == 0) {
			return doc, false
		}
	}
	end := strings.LastIndex(doc, "</resolutions>")
	if end < 0 {
		return doc, false
	}
	// indent like the list itself
	start := strings.LastIndex(doc[:end], "\n") + 1
	ind := doc[start:end]
	if strings.TrimSpace(ind) != "" { // </resolutions> shares its line: insert right before it
		doc = doc[:end] + "\n" + doc[end:]
		start, ind = end+1, ""
	}
	unit := ind
	if unit == "" {
		unit = "\t"
	}
	in1, in2 := ind+unit, ind+unit+unit
	entry := in1 + "<resolution>\n" +
		fmt.Sprintf("%s<width>%d</width>\n%s<height>%d</height>\n%s<refresh_rate>%d</refresh_rate>\n", in2, w, in2, h, in2, refresh) +
		in1 + "</resolution>\n"
	return doc[:start] + entry + doc[start:], true
}
