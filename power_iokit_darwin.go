package main

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include <stdint.h>
struct power_monitor;
struct power_monitor *start_power_monitor(uintptr_t handle);
void stop_power_monitor(struct power_monitor *monitor);
*/
import "C"

import (
	"errors"
	"runtime/cgo"
)

func subscribeSystemPower(callback func(string)) (func(), error) {
	handle := cgo.NewHandle(callback)
	monitor := C.start_power_monitor(C.uintptr_t(handle))
	if monitor == nil {
		handle.Delete()
		return nil, errors.New("cannot register with IOKit for system power notifications")
	}
	return func() {
		C.stop_power_monitor(monitor)
		handle.Delete()
	}, nil
}

//export niaoPowerEvent
func niaoPowerEvent(handle C.uintptr_t, sleeping C.int) {
	callback := cgo.Handle(handle).Value().(func(string))
	if sleeping != 0 {
		callback("sleep")
	} else {
		callback("wake")
	}
}
