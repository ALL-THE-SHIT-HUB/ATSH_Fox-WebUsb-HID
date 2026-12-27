#include <hidapi.h>
#include <sys/stat.h>
#include <stdint.h>
#include <string.h>

struct fox_hid_generation {
	uint64_t first, second, third;
	unsigned parent, siblings;
};

int fox_hid_generation(const char *path, struct fox_hid_generation *out) {
	// The minor number can be reused immediately. sysfs allocates a new
	// kernfs inode for each device attachment, independently of the minor.
	if (strncmp(path, "/dev/hidraw", 11) != 0)
		return 0;
	const char *number = path + 11;
	size_t digits = strspn(number, "0123456789");
	if (!digits || digits > 10 || number[digits] != '\0')
		return 0;
	char sysfs[sizeof("/sys/class/hidraw/hidraw") + 10];
	memcpy(sysfs, "/sys/class/hidraw/hidraw", sizeof("/sys/class/hidraw/hidraw") - 1);
	memcpy(sysfs + sizeof("/sys/class/hidraw/hidraw") - 1, number, digits + 1);
	struct stat node, entry;
	if (lstat(path, &node) != 0 || !S_ISCHR(node.st_mode) || stat(sysfs, &entry) != 0)
		return 0;
	out->first = (uint64_t) entry.st_ino;
	out->second = (uint64_t) node.st_ino;
	out->third = (uint64_t) node.st_dev;
	return 1;
}

void fox_hid_prepare(void) {}
void fox_hid_prepare_handle(hid_device *dev) { (void) dev; }
