//go:build windows

package winsec

import (
	"errors"
	"fmt"
	"os"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	tgerr "tg-agent-cli/internal/errors"
)

const (
	HardenedRegistryPath  = `SOFTWARE\tg-agent-cli`
	HardenedRegistryValue = "HardenedPolicy"

	// Win32 ACL / ACE constants for strict DACL inspection.
	aclSizeInformationClass = 2
	accessAllowedACEType    = 0
	accessDeniedACEType     = 1
	fileDeleteChild         = uint32(0x00000040)

	// Any write, delete, ACL-mutation, or generic-all bit granted to a non-admin SID fails closed.
	forbiddenNonAdminAccessMask uint32 = windows.FILE_WRITE_DATA |
		windows.FILE_APPEND_DATA |
		windows.FILE_WRITE_EA |
		fileDeleteChild |
		windows.FILE_WRITE_ATTRIBUTES |
		windows.DELETE |
		windows.WRITE_DAC |
		windows.WRITE_OWNER |
		windows.GENERIC_WRITE |
		windows.GENERIC_ALL |
		windows.MAXIMUM_ALLOWED

	// Protected SDDL: SYSTEM Full, Builtin Administrators Full, Builtin Users Read+Execute only.
	hardenedDirSDDL  = "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;BU)"
	hardenedFileSDDL = "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;BU)"
)

var (
	modAdvapi32           = windows.NewLazySystemDLL("advapi32.dll")
	procGetAclInformation = modAdvapi32.NewProc("GetAclInformation")
	procGetAce            = modAdvapi32.NewProc("GetAce")
)

type aclSizeInfo struct {
	AceCount      uint32
	AclBytesInUse uint32
	AclBytesFree  uint32
}

type aceHeader struct {
	AceType  byte
	AceFlags byte
	AceSize  uint16
}

type accessAllowedACE struct {
	Header   aceHeader
	Mask     uint32
	SidStart uint32
}

// IsHardenedPolicyEnabled checks HKLM\SOFTWARE\tg-agent-cli\HardenedPolicy == 1.
// Missing key/value or explicit 0 means dev_unprotected; any unexpected value fails closed.
func IsHardenedPolicyEnabled() (bool, error) {
	k, err := registry.OpenKey(registry.LOCAL_MACHINE, HardenedRegistryPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, tgerr.PolicyDenied("failed to query HKLM hardened policy flag").WithCause(err)
	}
	defer k.Close()

	val, _, err := k.GetIntegerValue(HardenedRegistryValue)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return false, nil
		}
		return false, tgerr.PolicyDenied("failed to read HKLM HardenedPolicy value").WithCause(err)
	}
	switch val {
	case 0:
		return false, nil
	case 1:
		return true, nil
	default:
		return false, tgerr.PolicyDenied(fmt.Sprintf("invalid HKLM HardenedPolicy value %d (expected 0 or 1)", val))
	}
}

// SetHardenedPolicyRegistry sets HKLM\SOFTWARE\tg-agent-cli\HardenedPolicy (requires elevation).
func SetHardenedPolicyRegistry(enabled bool) error {
	k, _, err := registry.CreateKey(registry.LOCAL_MACHINE, HardenedRegistryPath, registry.SET_VALUE)
	if err != nil {
		return tgerr.PolicyDenied("failed to open/create HKLM hardened policy key (admin elevation required)").WithCause(err)
	}
	defer k.Close()

	var v uint32
	if enabled {
		v = 1
	}
	if err := k.SetDWordValue(HardenedRegistryValue, v); err != nil {
		return tgerr.PolicyDenied("failed to set HKLM HardenedPolicy DWORD").WithCause(err)
	}
	return nil
}

// VerifyHardenedPolicyPaths validates both directory and file security descriptors for hardened mode.
func VerifyHardenedPolicyPaths(dirPath, filePath string) error {
	if err := VerifyHardenedSecurity(dirPath); err != nil {
		return err
	}
	if err := VerifyHardenedSecurity(filePath); err != nil {
		return err
	}
	return nil
}

// VerifyHardenedSecurity enforces INV-POLICY-01 on an NTFS directory or file:
//  1. Must not be a reparse point / symlink / junction.
//  2. Owner SID ∈ {BUILTIN\Administrators (S-1-5-32-544), NT AUTHORITY\SYSTEM (S-1-5-18)}.
//  3. SE_DACL_PROTECTED (D:P) flag MUST be set (no inherited ACEs from C:\ProgramData).
//  4. Non-NULL DACL with zero write/DELETE/WRITE_DAC/WRITE_OWNER/GENERIC_ALL ACEs for non-admin SIDs.
func VerifyHardenedSecurity(path string) error {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return tgerr.PolicyDenied(fmt.Sprintf("invalid hardened policy path %q", path)).WithCause(err)
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return tgerr.PolicyDenied(fmt.Sprintf("hardened policy path %q cannot be inspected", path)).WithCause(err)
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return tgerr.PolicyDenied(fmt.Sprintf("hardened policy path %q is a symlink/reparse point (disallowed)", path))
	}

	sd, err := windows.GetNamedSecurityInfo(
		path,
		windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION,
	)
	if err != nil {
		return tgerr.PolicyDenied(fmt.Sprintf("failed to read Windows security descriptor for %q", path)).WithCause(err)
	}
	return VerifySecurityDescriptor(sd, path)
}

// VerifySecurityDescriptor verifies owner, D:P control flag, and non-admin ACE masks on a Win32 SECURITY_DESCRIPTOR.
func VerifySecurityDescriptor(sd *windows.SECURITY_DESCRIPTOR, label string) error {
	if sd == nil {
		return tgerr.PolicyDenied(fmt.Sprintf("security descriptor for %q is nil", label))
	}

	adminSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return tgerr.PolicyDenied("failed to resolve Builtin Administrators SID").WithCause(err)
	}
	systemSID, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return tgerr.PolicyDenied("failed to resolve LocalSystem SID").WithCause(err)
	}

	// 1. Owner SID check.
	owner, _, err := sd.Owner()
	if err != nil || owner == nil {
		return tgerr.PolicyDenied(fmt.Sprintf("missing owner SID on %q", label)).WithCause(err)
	}
	if !owner.Equals(adminSID) && !owner.Equals(systemSID) {
		return tgerr.PolicyDenied(fmt.Sprintf("owner SID %s on %q is neither Administrators nor SYSTEM", owner.String(), label))
	}

	// 2. SE_DACL_PROTECTED (D:P) control bit check.
	ctrl, _, err := sd.Control()
	if err != nil {
		return tgerr.PolicyDenied(fmt.Sprintf("failed to read security descriptor control bits on %q", label)).WithCause(err)
	}
	if ctrl&windows.SE_DACL_PROTECTED == 0 {
		return tgerr.PolicyDenied(fmt.Sprintf("DACL on %q is NOT protected (missing SE_DACL_PROTECTED / D:P)", label))
	}

	// 3. Non-NULL DACL presence check.
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return tgerr.PolicyDenied(fmt.Sprintf("DACL on %q is missing or NULL (fail-closed)", label)).WithCause(err)
	}

	// 4. Enumerate every ACE and reject forbidden rights for any SID outside {Administrators, SYSTEM}.
	var sizeInfo aclSizeInfo
	r1, _, callErr := procGetAclInformation.Call(
		uintptr(unsafe.Pointer(dacl)),
		uintptr(unsafe.Pointer(&sizeInfo)),
		unsafe.Sizeof(sizeInfo),
		uintptr(aclSizeInformationClass),
	)
	if r1 == 0 {
		return tgerr.PolicyDenied(fmt.Sprintf("GetAclInformation failed for %q", label)).WithCause(callErr)
	}

	for i := uint32(0); i < sizeInfo.AceCount; i++ {
		var hdr *aceHeader
		r1, _, aceErr := procGetAce.Call(
			uintptr(unsafe.Pointer(dacl)),
			uintptr(i),
			uintptr(unsafe.Pointer(&hdr)),
		)
		if r1 == 0 || hdr == nil {
			return tgerr.PolicyDenied(fmt.Sprintf("GetAce(%d) failed for %q", i, label)).WithCause(aceErr)
		}

		switch hdr.AceType {
		case accessDeniedACEType:
			// Explicit DENY ACEs only restrict permissions; safe.
			continue
		case accessAllowedACEType:
			ace := (*accessAllowedACE)(unsafe.Pointer(hdr))
			sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
			if !sid.IsValid() {
				return tgerr.PolicyDenied(fmt.Sprintf("invalid SID in ACE %d on %q", i, label))
			}
			if sid.Equals(adminSID) || sid.Equals(systemSID) {
				continue
			}
			if ace.Mask&forbiddenNonAdminAccessMask != 0 {
				return tgerr.PolicyDenied(fmt.Sprintf(
					"non-admin SID %s has forbidden access mask 0x%08x on %q",
					sid.String(), ace.Mask, label,
				))
			}
		default:
			// Unknown or object-based ACE types are rejected fail-closed.
			return tgerr.PolicyDenied(fmt.Sprintf("unsupported ACE type %d on %q (fail-closed)", hdr.AceType, label))
		}
	}

	return nil
}

// TakeOwnershipAndHardenDir defends against pre-squatting in %ProgramData%\tg-agent-cli:
// rejects symlinks/junctions, takes ownership as BUILTIN\Administrators, and applies a
// protected D:P DACL granting SYSTEM/Administrators Full Control and Users Read+Execute only.
func TakeOwnershipAndHardenDir(dirPath string) error {
	p, err := windows.UTF16PtrFromString(dirPath)
	if err != nil {
		return tgerr.PolicyDenied("invalid policy directory path").WithCause(err)
	}
	if attrs, attrErr := windows.GetFileAttributes(p); attrErr == nil {
		if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return tgerr.PolicyDenied(fmt.Sprintf("refusing to harden symlink/junction at %q", dirPath))
		}
		if attrs&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
			return tgerr.PolicyDenied(fmt.Sprintf("expected directory at %q, found file", dirPath))
		}
	} else {
		if mkErr := os.MkdirAll(dirPath, 0755); mkErr != nil {
			return tgerr.PolicyDenied(fmt.Sprintf("failed to create hardened directory %q", dirPath)).WithCause(mkErr)
		}
	}

	// Best-effort enable SeTakeOwnershipPrivilege & SeRestorePrivilege in elevated admin token.
	_ = enableProcessPrivilege("SeTakeOwnershipPrivilege")
	_ = enableProcessPrivilege("SeRestorePrivilege")

	return applyOwnerAndProtectedDACL(dirPath, hardenedDirSDDL)
}

// HardenFile sets Owner = BUILTIN\Administrators and a protected D:P read-only-for-users DACL on filePath.
func HardenFile(filePath string) error {
	p, err := windows.UTF16PtrFromString(filePath)
	if err != nil {
		return tgerr.PolicyDenied("invalid policy file path").WithCause(err)
	}
	attrs, err := windows.GetFileAttributes(p)
	if err != nil {
		return tgerr.PolicyDenied(fmt.Sprintf("cannot inspect %q", filePath)).WithCause(err)
	}
	if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return tgerr.PolicyDenied(fmt.Sprintf("refusing to harden symlink/reparse point %q", filePath))
	}
	return applyOwnerAndProtectedDACL(filePath, hardenedFileSDDL)
}

func applyOwnerAndProtectedDACL(targetPath, sddl string) error {
	adminSID, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return tgerr.PolicyDenied("failed to resolve Administrators SID").WithCause(err)
	}

	// Step 1: Take ownership first so DACL replacement succeeds even on user-squatted paths.
	if err := windows.SetNamedSecurityInfo(
		targetPath,
		windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION,
		adminSID,
		nil,
		nil,
		nil,
	); err != nil {
		return tgerr.PolicyDenied(fmt.Sprintf("failed to take ownership of %q (run elevated)", targetPath)).WithCause(err)
	}

	// Step 2: Apply protected D:P DACL (breaking all inherited ACEs).
	sd, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return tgerr.PolicyDenied("failed to parse hardened SDDL").WithCause(err)
	}
	dacl, _, err := sd.DACL()
	if err != nil || dacl == nil {
		return tgerr.PolicyDenied("failed to extract DACL from hardened SDDL").WithCause(err)
	}

	if err := windows.SetNamedSecurityInfo(
		targetPath,
		windows.SE_FILE_OBJECT,
		windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		nil,
		nil,
		dacl,
		nil,
	); err != nil {
		return tgerr.PolicyDenied(fmt.Sprintf("failed to apply protected D:P DACL on %q", targetPath)).WithCause(err)
	}

	return VerifyHardenedSecurity(targetPath)
}

func enableProcessPrivilege(privName string) error {
	var token windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_ADJUST_PRIVILEGES|windows.TOKEN_QUERY, &token); err != nil {
		return err
	}
	defer token.Close()

	var luid windows.LUID
	namePtr, err := windows.UTF16PtrFromString(privName)
	if err != nil {
		return err
	}
	if err := windows.LookupPrivilegeValue(nil, namePtr, &luid); err != nil {
		return err
	}
	tp := windows.Tokenprivileges{
		PrivilegeCount: 1,
		Privileges: [1]windows.LUIDAndAttributes{
			{
				Luid:       luid,
				Attributes: windows.SE_PRIVILEGE_ENABLED,
			},
		},
	}
	return windows.AdjustTokenPrivileges(token, false, &tp, 0, nil, nil)
}
