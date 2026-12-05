package server

import (
	"errors"
	"time"

	"overspan/internal/vcam"
	"overspan/internal/ws"
)

// A webcam session (viewer mode "camera") runs the other way round from a
// display: the device sends JPEG pictures from its camera, and the server
// writes them into a virtual camera (v4l2loopback on Linux, the OBS Virtual
// Camera on Windows) that programs here see as a webcam.
//
// Each binary message is a 4-byte header and a JPEG picture:
//
//	'O' 'C' turn flags
//
// turn is the clockwise quarter turns that make the picture upright, and bit 0
// of flags mirrors it. The server answers every picture with {"t":"ack"}, and
// the device keeps at most a couple of pictures in flight.

const camMaxFrame = 4 << 20 // a 1080p JPEG at high quality fits easily

var errCamFrame = errors.New("not a camera picture")

func parseCamFrame(b []byte) (jpeg []byte, rot int, mirror bool, err error) {
	if len(b) < 6 || b[0] != 'O' || b[1] != 'C' || b[2] > 3 {
		return nil, 0, false, errCamFrame
	}
	return b[4:], int(b[2]) * 90, b[3]&1 != 0, nil
}

// camSize keeps the asked picture size sane; 0 means the 720p default.
func camSize(w, h int) (int, int) {
	if w <= 0 || h <= 0 {
		return 1280, 720
	}
	return max(160, min(1920, w)) &^ 1, max(120, min(1920, h)) &^ 1
}

// claimCamera picks a free loopback device and opens it for this viewer.
func (s *Server) claimCamera(id string, w, h int) (*vcam.Writer, error) {
	devs := vcam.List()
	if len(devs) == 0 {
		return nil, vcam.ErrNone
	}
	w, h = camSize(w, h)
	err := vcam.ErrBusy
	for _, d := range devs {
		s.mu.Lock()
		_, taken := s.cams[d.Path]
		if !taken && !d.Busy {
			s.cams[d.Path] = id
		}
		s.mu.Unlock()
		if taken || d.Busy {
			continue
		}
		cw, e := vcam.Open(d.Path, w, h)
		if e == nil {
			if cw.Label == "" {
				cw.Label = d.Label
			}
			return cw, nil
		}
		s.mu.Lock()
		delete(s.cams, d.Path)
		s.mu.Unlock()
		err = e
	}
	return nil, err
}

func (s *Server) releaseCamera(cw *vcam.Writer) {
	cw.Close()
	s.mu.Lock()
	delete(s.cams, cw.Path)
	s.mu.Unlock()
}

func camErrText(err error) string {
	switch {
	case errors.Is(err, vcam.ErrNone):
		return "This computer has no virtual camera yet. On the computer, run: overspan install-camera"
	case errors.Is(err, vcam.ErrBusy):
		return "Another program or device is already using the computer's virtual camera."
	}
	return "The computer could not open its virtual camera: " + err.Error()
}

// takeCamFrame is called by readLoop for every binary message. A picture that
// arrives while the previous one is still waiting replaces it; the dropped one
// is acknowledged at once so the device's credits stay balanced.
func (v *Viewer) takeCamFrame(b []byte) {
	select {
	case v.camFrames <- b:
		return
	default:
	}
	select {
	case <-v.camFrames:
		v.conn.Write(ws.OpText, []byte(`{"t":"ack"}`))
	default:
	}
	select {
	case v.camFrames <- b:
	default:
		v.conn.Write(ws.OpText, []byte(`{"t":"ack"}`))
	}
}

func (v *Viewer) cameraLoop(h hello) {
	s := v.s
	cw, err := s.claimCamera(v.ID, h.Width, h.Height)
	// The device's previous session (say the app reconnecting at a new size)
	// may still be letting go of it: give it a moment.
	for end := time.Now().Add(2 * time.Second); errors.Is(err, vcam.ErrBusy) && time.Now().Before(end); {
		select {
		case <-v.done:
			return
		case <-time.After(150 * time.Millisecond):
		}
		cw, err = s.claimCamera(v.ID, h.Width, h.Height)
	}
	if err != nil {
		s.logf("error", "No webcam for %s: %v", v.Name, err)
		v.sendErr("camera", camErrText(err))
		return
	}
	defer s.releaseCamera(cw)
	v.conn.SetReadLimit(camMaxFrame)
	v.mu.Lock()
	v.output = cw.Path
	v.mu.Unlock()
	v.setSize(cw.W, cw.H)
	s.mu.Lock()
	name := s.settings.ServerName
	s.mu.Unlock()
	v.send(map[string]any{
		"t": "ready", "mode": "camera", "id": v.ID, "server": name, "input": false,
		"camera": map[string]any{"path": cw.Path, "label": cw.Label, "w": cw.W, "h": cw.H},
	})
	v.setState("live")
	s.logf("info", "%s is the webcam “%s” (%s, %dx%d)", v.Name, cw.Label, cw.Path, cw.W, cw.H)

	ping := time.NewTicker(3 * time.Second)
	defer ping.Stop()
	var winFrames, winBytes int64
	winStart := time.Now()
	badShown := false
	for {
		select {
		case <-v.done:
			return
		case <-ping.C:
			v.conn.Ping()
			continue
		case b := <-v.camFrames:
			pic, rot, mirror, err := parseCamFrame(b)
			if err == nil {
				err = writePicture(cw, pic, rot, mirror)
			}
			v.send(map[string]string{"t": "ack"})
			if err != nil {
				var werr writeErr
				if errors.As(err, &werr) {
					s.logf("error", "Writing to %s failed: %v", cw.Path, err)
					v.sendErr("camera", "The computer's virtual camera stopped working.")
					v.stop("")
					return
				}
				if !badShown {
					badShown = true
					s.logf("warn", "Skipping a bad picture from %s: %v", v.Name, err)
				}
				continue
			}
			v.frames.Add(1)
			v.bytes.Add(int64(len(b)))
			v.lastAt.Store(time.Now().UnixNano())
			winFrames++
			winBytes += int64(len(b))
		}
		if el := time.Since(winStart); el >= time.Second {
			v.statFPS.Store(int64(float64(winFrames) / el.Seconds() * 100))
			v.statKBps.Store(int64(float64(winBytes) / el.Seconds() / 1024))
			winFrames, winBytes, winStart = 0, 0, time.Now()
		}
	}
}

// writeErr marks a failure of the device itself, as opposed to a bad picture.
type writeErr struct{ error }

func (e writeErr) Unwrap() error { return e.error }

func writePicture(cw *vcam.Writer, pic []byte, rot int, mirror bool) error {
	img, err := vcam.Decode(pic)
	if err != nil {
		return err
	}
	if err := cw.Write(img, rot, mirror); err != nil {
		return writeErr{err}
	}
	return nil
}
