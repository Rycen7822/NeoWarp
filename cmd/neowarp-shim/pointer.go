package main

import (
	"time"

	"github.com/Rycen7822/NeoWarp/platform/sxs"
)

const (
	pointerSchemaVersion = sxs.PointerSchemaVersion
	pointerFileName      = sxs.PointerFileName
	updatePokeFileName   = sxs.UpdatePokeFileName
	versionsDirName      = sxs.VersionsDirName
	checksumsFileName    = sxs.ChecksumsFileName
	verifiedStampName    = sxs.VerifiedStampName

	defaultTargetExe    = sxs.DefaultTargetExe
	defaultGhosttyVTDLL = sxs.DefaultGhosttyVTDLL
	defaultConPTYDLL    = sxs.DefaultConPTYDLL
)

// CurrentPointer aliases platform/sxs.CurrentPointer.
type CurrentPointer = sxs.CurrentPointer

// ResolvedTarget aliases platform/sxs.ResolvedTarget.
type ResolvedTarget = sxs.ResolvedTarget

// SwitchOptions aliases platform/sxs.SwitchOptions.
type SwitchOptions = sxs.SwitchOptions

func ValidateVersion(v string) error {
	return sxs.ValidateVersion(v)
}

func ValidateSafeFilename(name string) error {
	return sxs.ValidateSafeFilename(name)
}

func ValidateSHA256Hex(digest string) (string, error) {
	return sxs.ValidateSHA256Hex(digest)
}

func ReadCurrentPointer(appRoot string) (CurrentPointer, error) {
	return sxs.ReadCurrentPointer(appRoot)
}

func ResolveAndVerify(appRoot string, ptr CurrentPointer) (ResolvedTarget, error) {
	return sxs.ResolveAndVerify(appRoot, ptr)
}

func ResolveFastOrVerify(appRoot string, ptr CurrentPointer) (ResolvedTarget, error) {
	return sxs.ResolveFastOrVerify(appRoot, ptr)
}

func tryResolveFast(appRoot string, ptr CurrentPointer) (ResolvedTarget, bool) {
	return sxs.TryResolveFast(appRoot, ptr)
}

func evalExistingPath(path string) (string, error) {
	return sxs.EvalExistingPath(path)
}

func evalExistingDir(path string) (string, error) {
	return sxs.EvalExistingDir(path)
}

func isSubpathStrict(parent, child string) bool {
	return sxs.IsSubpathStrict(parent, child)
}

func HashFileSHA256(path string) (string, error) {
	return sxs.FileSHA256(path)
}

func VerifySHA256File(path, wantHex string) error {
	return sxs.VerifySHA256File(path, wantHex)
}

func WriteCurrentPointerAtomic(appRoot string, ptr CurrentPointer) error {
	return sxs.WriteCurrentPointerAtomic(appRoot, ptr)
}

func UpdatePokePath(appRoot string) string {
	return sxs.UpdatePokePath(appRoot)
}

func PokeUpdateSignal(appRoot string) {
	sxs.PokeUpdateSignal(appRoot)
}

func SwitchVersion(appRoot, newVer string, opts SwitchOptions) (CurrentPointer, error) {
	return sxs.SwitchVersion(appRoot, newVer, opts)
}

func RollbackVersion(appRoot string, nowFn func() time.Time) (CurrentPointer, error) {
	return sxs.RollbackVersion(appRoot, nowFn)
}

func ParseSHA256Sums(path string) (map[string]string, error) {
	return sxs.ParseSHA256Sums(path)
}
