package tld

import (
	_ "embed"
	"strings"
)

//go:embed iana_tlds.txt
var ianaTLDsRaw string

func init() {
	for _, line := range strings.Split(ianaTLDsRaw, "\n") {
		entry := strings.ToLower(strings.TrimSpace(line))
		if entry == "" || strings.HasPrefix(entry, "#") {
			continue
		}
		if _, isRed := redTLDs[entry]; isRed {
			continue
		}
		yellowTLDs[entry] = true
	}
}
