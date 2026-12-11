//go:build !darwin || !cgo

package main

import "errors"

func subscribeSystemPower(func(string)) (func(), error) {
	return nil, errors.New("local.iokit_power_monitor requires macOS with cgo")
}
