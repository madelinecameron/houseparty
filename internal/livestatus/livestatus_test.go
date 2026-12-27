package livestatus

import (
	"errors"
	"strings"
	"testing"
)

func TestReportNamesTheSourceAndNothingItSaid(t *testing.T) {
	var got []string
	report([]error{errors.New("hetzner: 401 SENTINEL-BODY"), errors.New("proxmox guests: SENTINEL-TOKEN")}, func(s string) { got = append(got, s) })
	if strings.Join(got, "|") != "hetzner could not be read|proxmox guests could not be read" {
		t.Errorf("got %q", got)
	}
}
