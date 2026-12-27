#include <hidapi_darwin.h>
#include <IOKit/IOKitLib.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

struct fox_hid_generation {
	uint64_t first, second, third;
	unsigned parent, siblings;
};

int fox_hid_generation(const char *path, struct fox_hid_generation *out) {
	// HIDAPI 0.14+ identifies the IOKit service by its per-attachment ID.
	if (strncmp(path, "DevSrvsID:", 10) != 0)
		return 0;
	char *end;
	uint64_t id = strtoull(path + 10, &end, 10);
	if (id == 0 || *end != '\0')
		return 0;
	io_service_t service = IOServiceGetMatchingService(kIOMainPortDefault, IORegistryEntryIDMatching(id));
	if (service == IO_OBJECT_NULL)
		return 0;
	IOObjectRelease(service);
	out->first = id;
	return 1;
}

void fox_hid_prepare(void) { hid_darwin_set_open_exclusive(0); }
void fox_hid_prepare_handle(hid_device *dev) { (void) dev; }
