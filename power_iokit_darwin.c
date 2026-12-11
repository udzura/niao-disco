#include <IOKit/IOMessage.h>
#include <IOKit/pwr_mgt/IOPMLib.h>
#include <dispatch/dispatch.h>
#include <stdlib.h>
#include "_cgo_export.h"

struct power_monitor {
    uintptr_t handle;
    io_connect_t root;
    io_object_t notifier;
    IONotificationPortRef port;
    dispatch_queue_t queue;
};

static void power_changed(void *ref, io_service_t service, natural_t type, void *token) {
    struct power_monitor *monitor = ref;
    switch (type) {
    case kIOMessageCanSystemSleep:
        IOAllowPowerChange(monitor->root, (intptr_t)token);
        break;
    case kIOMessageSystemWillSleep:
        niaoPowerEvent(monitor->handle, 1);
        IOAllowPowerChange(monitor->root, (intptr_t)token);
        break;
    case kIOMessageSystemHasPoweredOn:
        niaoPowerEvent(monitor->handle, 0);
        break;
    }
}

struct power_monitor *start_power_monitor(uintptr_t handle) {
    struct power_monitor *monitor = calloc(1, sizeof(*monitor));
    if (!monitor) return NULL;
    monitor->handle = handle;
    monitor->root = IORegisterForSystemPower(monitor, &monitor->port, power_changed, &monitor->notifier);
    if (!monitor->root) {
        free(monitor);
        return NULL;
    }
    monitor->queue = dispatch_queue_create("niao-disco.power", DISPATCH_QUEUE_SERIAL);
    IONotificationPortSetDispatchQueue(monitor->port, monitor->queue);
    return monitor;
}

static void unregister_power(void *ref) {
    struct power_monitor *monitor = ref;
    IODeregisterForSystemPower(&monitor->notifier);
    IONotificationPortDestroy(monitor->port);
    IOServiceClose(monitor->root);
}

void stop_power_monitor(struct power_monitor *monitor) {
    // Serialize teardown with callbacks before releasing their Go handle.
    dispatch_sync_f(monitor->queue, monitor, unregister_power);
    dispatch_release(monitor->queue);
    free(monitor);
}
