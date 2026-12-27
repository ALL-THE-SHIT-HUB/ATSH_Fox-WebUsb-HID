#include <hidapi_winapi.h>
#include <windows.h>
#include <cfgmgr32.h>
#include <setupapi.h>
#include <initguid.h>
#include <devpkey.h>

struct fox_hid_generation {
	uint64_t first, second, third;
	unsigned parent, siblings;
};

static int usb_parent_stamp(DEVINST device, FILETIME *stamp) {
	wchar_t id[MAX_DEVICE_ID_LEN];
	if (CM_Get_Device_IDW(device, id, MAX_DEVICE_ID_LEN, 0) != CR_SUCCESS || _wcsnicmp(id, L"USB\\", 4) != 0)
		return 0;
	DEVPROPTYPE type;
	ULONG size = sizeof(*stamp);
	return CM_Get_DevNode_PropertyW(device, &DEVPKEY_Device_LastArrivalDate, &type, (BYTE *) stamp, &size, 0) == CR_SUCCESS
		&& type == DEVPROP_TYPE_FILETIME && size == sizeof(*stamp) && (stamp->dwLowDateTime || stamp->dwHighDateTime);
}

int fox_hid_generation(const char *path, struct fox_hid_generation *out) {
	wchar_t wide_path[4096];
	if (!MultiByteToWideChar(CP_UTF8, MB_ERR_INVALID_CHARS, path, -1, wide_path, 4096))
		return 0;

	HDEVINFO devices = SetupDiCreateDeviceInfoList(NULL, NULL);
	if (devices == INVALID_HANDLE_VALUE)
		return 0;

	SP_DEVICE_INTERFACE_DATA iface = { .cbSize = sizeof(iface) };
	SP_DEVINFO_DATA device = { .cbSize = sizeof(device) };
	int found = SetupDiOpenDeviceInterfaceW(devices, wide_path, 0, &iface);
	found = found && (iface.Flags & SPINT_ACTIVE) && !(iface.Flags & SPINT_REMOVED);
	if (found) {
		// SetupDi fills DeviceInfoData even when queried without a path result buffer.
		DWORD required;
		found = !SetupDiGetDeviceInterfaceDetailW(devices, &iface, NULL, 0, &required, &device)
			&& GetLastError() == ERROR_INSUFFICIENT_BUFFER;
	}
	SetupDiDestroyDeviceInfoList(devices);
	if (!found)
		return 0;

	DEVINST parent, child;
	FILETIME arrival;
	if (CM_Get_Parent(&parent, device.DevInst, 0) != CR_SUCCESS || !usb_parent_stamp(parent, &arrival)
		|| CM_Get_Child(&child, parent, 0) != CR_SUCCESS)
		return 0;

	// Windows splits physical HID interfaces into one node per top-level
	// collection. Confirm that HIDAPI's list covers all such sibling nodes.
	unsigned siblings = 0, examined = 0;
	CONFIGRET status;
	int found_self = 0;
	do {
		if (++examined > 128)
			return 0;
		wchar_t id[MAX_DEVICE_ID_LEN];
		if (CM_Get_Device_IDW(child, id, MAX_DEVICE_ID_LEN, 0) != CR_SUCCESS)
			return 0;
		if (_wcsnicmp(id, L"HID\\", 4) == 0)
			++siblings;
		if (child == device.DevInst)
			found_self = 1;
		status = CM_Get_Sibling(&child, child, 0);
	} while (status == CR_SUCCESS);
	if (!found_self || !siblings || status != CR_NO_SUCH_DEVNODE)
		return 0;

	out->first = ((uint64_t) arrival.dwHighDateTime << 32) | arrival.dwLowDateTime;
	out->second = device.DevInst;
	out->parent = parent;
	out->siblings = siblings;
	return 1;
}

void fox_hid_prepare(void) {}

void fox_hid_prepare_handle(hid_device *dev) {
	// HIDAPI's Win32 timeout may return while a write still uses the
	// caller's report buffer. Wait for completion; the host RPC timeout
	// remains the upper bound for callers, and an I/O is never replayed.
	hid_winapi_set_write_timeout(dev, INFINITE);
}
