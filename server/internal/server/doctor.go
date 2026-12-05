package server

import "os/exec"

// Check is one line of the system check.
type Check struct {
	Name   string `json:"name"`
	Status string `json:"status"` // ok | warn | fail
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

// Doctor inspects the session and reports what works.
func (s *Server) Doctor() []Check {
	return RunDoctor(s.backend, s.note, s.injErr)
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// adbCheck reports whether adb can carry devices over the cable.
func adbCheck() Check {
	if _, err := exec.LookPath("adb"); err != nil {
		return Check{Name: "USB through adb", Status: "ok", Detail: "optional, not installed: only needed to open the viewer in a phone's browser over USB"}
	}
	return Check{Name: "USB through adb", Status: "ok", Detail: "adb found: devices with USB debugging on can also use their browser over the cable"}
}
