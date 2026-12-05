package server

import "errors"

// On Windows, Android devices on a cable are reached through adb only:
// switching a phone into accessory mode needs a WinUSB driver bound to it,
// which Overspan does not install.

type appDev struct {
	USBDevice
	busy bool
}

var errNoAccessory = errors.New("on Windows, devices on a USB cable connect through adb (turn on USB debugging)")

func (s *Server) appScan(*usbLink)        {}
func (s *Server) appDrop(*usbLink)        {}
func (s *Server) appConnect(string) error { return errNoAccessory }
func (s *Server) appSkip(string) error    { return errNoAccessory }
