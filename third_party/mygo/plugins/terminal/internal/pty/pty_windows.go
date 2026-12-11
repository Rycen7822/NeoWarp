package pty

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"
)

// ConPTYEnvVar selects an explicit bundled conpty.dll path (or "kernel32.dll"
// to force the system ConPTY implementation).
const ConPTYEnvVar = "NEOWARP_CONPTY_DLL"

var (
	kernel32                              = syscall.NewLazyDLL("kernel32.dll") // a KnownDLL
	procInitializeProcThreadAttributeList = kernel32.NewProc("InitializeProcThreadAttributeList")
	procUpdateProcThreadAttribute         = kernel32.NewProc("UpdateProcThreadAttribute")
	procDeleteProcThreadAttributeList     = kernel32.NewProc("DeleteProcThreadAttributeList")
	procRtlGetVersion                     = syscall.NewLazyDLL("ntdll.dll").NewProc("RtlGetVersion") // a KnownDLL
)

const (
	procThreadAttributePseudoConsole = 0x00020016
	extendedStartupInfoPresent       = 0x00080000
	createUnicodeEnvironment         = 0x00000400
)

type startupInfoEx struct {
	syscall.StartupInfo
	attributes uintptr
}

type conptyAPI struct {
	dllPath   string
	isBundled bool
	dll       *syscall.DLL
	create    *syscall.Proc
	resize    *syscall.Proc
	closeFn   *syscall.Proc
	clearFn   *syscall.Proc // official ClearPseudoConsole / ConptyClearPseudoConsole
	releaseFn *syscall.Proc // official ConptyReleasePseudoConsole / ReleasePseudoConsole
	showHide  *syscall.Proc // official ConptyShowHidePseudoConsole
}

var conptyLoader struct {
	mu          sync.Mutex
	defaultPath string
	cache       map[string]*conptyAPI
}

// SetConPTYDLL sets the explicit default ConPTY DLL path used by Start when no
// per-call override is passed. Pass "" to clear the override and resume normal
// resolution (NEOWARP_CONPTY_DLL -> next to exe -> kernel32.dll). Pass
// "kernel32.dll" to force the system ConPTY fallback.
func SetConPTYDLL(path string) {
	conptyLoader.mu.Lock()
	conptyLoader.defaultPath = strings.TrimSpace(path)
	conptyLoader.mu.Unlock()
}

// ConPTYDLL returns the explicit default ConPTY DLL path configured via
// SetConPTYDLL, or "" when unset.
func ConPTYDLL() string {
	conptyLoader.mu.Lock()
	defer conptyLoader.mu.Unlock()
	return conptyLoader.defaultPath
}

// StartWithConPTY starts a process in a Windows pseudo-terminal using the
// specified ConPTY DLL path. When conptyDLL is empty, resolution follows
// SetConPTYDLL -> $NEOWARP_CONPTY_DLL -> conpty.dll next to the executable ->
// kernel32.dll fallback. Pass "kernel32.dll" to select the system ConPTY
// backend explicitly.
func StartWithConPTY(o Options, conptyDLL string) (*PTY, error) {
	if o.Cols <= 0 || o.Rows <= 0 {
		o.Cols, o.Rows = 80, 24
	}
	if len(o.Args) == 0 {
		o.Args = []string{o.Path}
	}
	p := &PTY{exited: make(chan struct{})}
	if err := p.startWithDLL(o, conptyDLL); err != nil {
		return nil, err
	}
	go func() {
		p.code, p.waitErr = p.wait()
		close(p.exited)
	}()
	return p, nil
}

func resolveConPTYBackend(override string) (dllPath string, isBundled bool, err error) {
	chosen := strings.TrimSpace(override)
	source := "explicit ConPTY DLL"
	if chosen == "" {
		chosen = ConPTYDLL()
		source = "configured ConPTY DLL"
	}
	if chosen == "" {
		chosen = strings.TrimSpace(os.Getenv(ConPTYEnvVar))
		source = "$" + ConPTYEnvVar
	}
	if chosen != "" {
		if strings.EqualFold(chosen, "kernel32.dll") {
			return "kernel32.dll", false, nil
		}
		abs, absErr := filepath.Abs(chosen)
		if absErr != nil {
			return "", false, fmt.Errorf("pty: resolve %s %q: %w", source, chosen, absErr)
		}
		info, statErr := os.Stat(abs)
		if statErr != nil {
			return "", false, fmt.Errorf("pty: %s missing at %q: %w", source, abs, statErr)
		}
		if info.IsDir() {
			return "", false, fmt.Errorf("pty: %s %q is a directory", source, abs)
		}
		return abs, true, nil
	}

	// Next to the running executable (never search current working directory).
	if exe, exeErr := os.Executable(); exeErr == nil && exe != "" {
		candidate := filepath.Join(filepath.Dir(exe), "conpty.dll")
		if info, statErr := os.Stat(candidate); statErr == nil && !info.IsDir() {
			return candidate, true, nil
		}
	}

	return "kernel32.dll", false, nil
}

func loadConPTYAPI(override string) (*conptyAPI, error) {
	dllPath, isBundled, err := resolveConPTYBackend(override)
	if err != nil {
		return nil, err
	}

	key := strings.ToLower(dllPath)
	conptyLoader.mu.Lock()
	if api, ok := conptyLoader.cache[key]; ok {
		conptyLoader.mu.Unlock()
		return api, nil
	}
	conptyLoader.mu.Unlock()

	dll, err := syscall.LoadDLL(dllPath)
	if err != nil {
		if !isBundled {
			return nil, fmt.Errorf("pty: loading kernel32.dll: %w", err)
		}
		return nil, fmt.Errorf("pty: loading bundled conpty.dll %q: %w", dllPath, err)
	}

	api := &conptyAPI{dllPath: dllPath, isBundled: isBundled, dll: dll}
	if api.create, err = dll.FindProc("CreatePseudoConsole"); err != nil {
		if !isBundled {
			return nil, errors.New("pty: ConPTY needs Windows 10 1809 or later")
		}
		return nil, fmt.Errorf("pty: %s missing CreatePseudoConsole: %w", dllPath, err)
	}
	if api.resize, err = dll.FindProc("ResizePseudoConsole"); err != nil {
		return nil, fmt.Errorf("pty: %s missing ResizePseudoConsole: %w", dllPath, err)
	}
	if api.closeFn, err = dll.FindProc("ClosePseudoConsole"); err != nil {
		return nil, fmt.Errorf("pty: %s missing ClosePseudoConsole: %w", dllPath, err)
	}
	if p, findErr := dll.FindProc("ClearPseudoConsole"); findErr == nil {
		api.clearFn = p
	} else if p, findErr := dll.FindProc("ConptyClearPseudoConsole"); findErr == nil {
		api.clearFn = p
	}
	if isBundled {
		if p, findErr := dll.FindProc("ConptyReleasePseudoConsole"); findErr == nil {
			api.releaseFn = p
		} else if p, findErr := dll.FindProc("ReleasePseudoConsole"); findErr == nil {
			api.releaseFn = p
		}
		if p, findErr := dll.FindProc("ConptyShowHidePseudoConsole"); findErr == nil {
			api.showHide = p
		}
	}

	conptyLoader.mu.Lock()
	if conptyLoader.cache == nil {
		conptyLoader.cache = make(map[string]*conptyAPI)
	}
	if existing, ok := conptyLoader.cache[key]; ok {
		conptyLoader.mu.Unlock()
		_ = dll.Release()
		return existing, nil
	}
	conptyLoader.cache[key] = api
	conptyLoader.mu.Unlock()
	return api, nil
}

type sys struct {
	mu       sync.Mutex
	api      *conptyAPI
	console  uintptr // opaque HPCON, 0 once closed
	released bool
	in       *os.File
	out      *os.File
	process  syscall.Handle
	pid      int
}

func (p *PTY) start(o Options) error {
	return p.startWithDLL(o, "")
}

func (p *PTY) startWithDLL(o Options, conptyDLL string) error {
	api, err := loadConPTYAPI(conptyDLL)
	if err != nil {
		return err
	}
	// The console reads what is typed from inR and writes the output to
	// outW; this side writes to inW and reads outR.
	var inR, inW, outR, outW syscall.Handle
	if err := syscall.CreatePipe(&inR, &inW, nil, 0); err != nil {
		return fmt.Errorf("pty: %w", err)
	}
	if err := syscall.CreatePipe(&outR, &outW, nil, 0); err != nil {
		_ = syscall.CloseHandle(inR)
		_ = syscall.CloseHandle(inW)
		return fmt.Errorf("pty: %w", err)
	}
	var console uintptr
	r, _, _ := api.create.Call(
		coord(o.Cols, o.Rows), uintptr(inR), uintptr(outW), 0, uintptr(unsafe.Pointer(&console)),
	)
	// The console has its own copies of its ends.
	_ = syscall.CloseHandle(inR)
	_ = syscall.CloseHandle(outW)
	if r != 0 {
		_ = syscall.CloseHandle(inW)
		_ = syscall.CloseHandle(outR)
		return fmt.Errorf("pty: CreatePseudoConsole: %w", syscall.Errno(r&0xFFFF))
	}
	if api.showHide != nil {
		_, _, _ = api.showHide.Call(console, 1)
	}
	p.api = api
	p.console = console
	p.in = os.NewFile(uintptr(inW), "conpty-in")
	p.out = os.NewFile(uintptr(outR), "conpty-out")
	if err := p.spawn(o); err != nil {
		p.closeSync()
		return err
	}
	if api.releaseFn != nil {
		if hr, _, _ := api.releaseFn.Call(console); hr == 0 {
			p.released = true
		}
	}
	return nil
}

func (p *PTY) spawn(o Options) error {
	var size uintptr
	_, _, _ = procInitializeProcThreadAttributeList.Call(0, 1, 0, uintptr(unsafe.Pointer(&size)))
	list := make([]byte, size)
	r, _, err := procInitializeProcThreadAttributeList.Call(
		uintptr(unsafe.Pointer(&list[0])), 1, 0, uintptr(unsafe.Pointer(&size)),
	)
	if r == 0 {
		return fmt.Errorf("pty: InitializeProcThreadAttributeList: %w", err)
	}
	defer procDeleteProcThreadAttributeList.Call(uintptr(unsafe.Pointer(&list[0])))
	r, _, err = procUpdateProcThreadAttribute.Call(
		uintptr(unsafe.Pointer(&list[0])), 0, procThreadAttributePseudoConsole,
		p.console, unsafe.Sizeof(p.console), 0, 0,
	)
	if r == 0 {
		return fmt.Errorf("pty: UpdateProcThreadAttribute: %w", err)
	}
	si := startupInfoEx{attributes: uintptr(unsafe.Pointer(&list[0]))}
	si.Cb = uint32(unsafe.Sizeof(si))
	// The console's own standard handles: without invalid ones, a child of
	// a process whose output is redirected would write there instead.
	si.Flags = syscall.STARTF_USESTDHANDLES
	si.StdInput = syscall.InvalidHandle
	si.StdOutput = syscall.InvalidHandle
	si.StdErr = syscall.InvalidHandle

	cmdline, err := syscall.UTF16PtrFromString(commandLine(o.Path, o.Args))
	if err != nil {
		return err
	}
	var dir *uint16
	if o.Dir != "" {
		if dir, err = syscall.UTF16PtrFromString(o.Dir); err != nil {
			return err
		}
	}
	var env *uint16
	if o.Env != nil {
		block := environmentBlock(o.Env)
		env = &block[0]
	}
	var pi syscall.ProcessInformation
	flags := uint32(extendedStartupInfoPresent | createUnicodeEnvironment)
	err = syscall.CreateProcess(nil, cmdline, nil, nil, false, flags, env, dir, &si.StartupInfo, &pi)
	if err != nil {
		return fmt.Errorf("pty: starting %s: %w", o.Path, err)
	}
	_ = syscall.CloseHandle(pi.Thread)
	p.mu.Lock()
	p.process, p.pid = pi.Process, int(pi.ProcessId)
	p.mu.Unlock()
	return nil
}

func (p *PTY) wait() (int, error) {
	p.mu.Lock()
	proc := p.process
	p.mu.Unlock()
	if proc == 0 {
		return 0, errors.New("pty: process handle unavailable")
	}
	if _, err := syscall.WaitForSingleObject(proc, syscall.INFINITE); err != nil {
		return 0, err
	}
	var code uint32
	err := syscall.GetExitCodeProcess(proc, &code)
	p.mu.Lock()
	if p.process == proc {
		p.process = 0
	}
	p.mu.Unlock()
	_ = syscall.CloseHandle(proc)
	return int(code), err
}

// Read reads the output of the process; it returns io.EOF naturally once all
// attached processes exit (with bundled ConptyReleasePseudoConsole) or after
// Close drains remaining buffered output.
func (p *PTY) Read(b []byte) (int, error) { return p.out.Read(b) }

// Write types b into the terminal.
func (p *PTY) Write(b []byte) (int, error) {
	n, err := p.in.Write(b)
	if errors.Is(err, os.ErrClosed) {
		err = ErrClosed
	}
	return n, err
}

// Resize sets the size of the terminal via official ResizePseudoConsole.
func (p *PTY) Resize(cols, rows, width, height int) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.console == 0 || p.api == nil {
		return ErrClosed
	}
	if r, _, _ := p.api.resize.Call(p.console, coord(cols, rows)); r != 0 {
		return fmt.Errorf("pty: ResizePseudoConsole: %w", syscall.Errno(r&0xFFFF))
	}
	return nil
}

// ClearScreen calls official ClearPseudoConsole when exported by the loaded
// ConPTY DLL (bundled MIT conpty.dll). It never dereferences undocumented
// HPCON internal structures; on system kernel32.dll where ClearPseudoConsole
// is not exported, it returns errors.ErrUnsupported.
func (p *PTY) ClearScreen() error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.console == 0 {
		return nil
	}
	if p.api == nil || p.api.clearFn == nil {
		return errors.ErrUnsupported
	}
	// Official signature: HRESULT ConptyClearPseudoConsole(HPCON, BOOL keepCursorRow).
	// keepCursorRow=1 preserves the active prompt row at the top of the viewport.
	if r, _, _ := p.api.clearFn.Call(p.console, 1); r != 0 {
		return fmt.Errorf("pty: ClearPseudoConsole: %w", syscall.Errno(r&0xFFFF))
	}
	return nil
}

// ShowHide invokes official ConptyShowHidePseudoConsole when exported by the
// loaded ConPTY DLL, or returns errors.ErrUnsupported otherwise.
func (p *PTY) ShowHide(show bool) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.console == 0 {
		return ErrClosed
	}
	if p.api == nil || p.api.showHide == nil {
		return errors.ErrUnsupported
	}
	flag := uintptr(0)
	if show {
		flag = 1
	}
	if r, _, _ := p.api.showHide.Call(p.console, flag); r != 0 {
		return fmt.Errorf("pty: ConptyShowHidePseudoConsole: %w", syscall.Errno(r&0xFFFF))
	}
	return nil
}

// Backend returns the loaded ConPTY DLL path ("kernel32.dll" or full path to
// bundled conpty.dll).
func (p *PTY) Backend() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.api == nil {
		return ""
	}
	return p.api.dllPath
}

// IsBundledConPTY reports whether this PTY uses an explicit/bundled conpty.dll
// rather than system kernel32.dll.
func (p *PTY) IsBundledConPTY() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.api != nil && p.api.isBundled
}

// Released reports whether ConptyReleasePseudoConsole succeeded after spawn,
// allowing the output pipe to reach io.EOF naturally when the child exits.
func (p *PTY) Released() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.released
}

// SupportsClearScreen reports whether the loaded ConPTY DLL exports official
// ClearPseudoConsole.
func (p *PTY) SupportsClearScreen() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.api != nil && p.api.clearFn != nil
}

// windowsBuild returns the build of Windows 10 or 11, the maximum on a
// later major version. RtlGetVersion tells the version whatever the
// executable's manifest declares.
var windowsBuild = sync.OnceValue(func() uint32 {
	var v struct {
		size, major, minor, build, platform uint32
		servicePack                         [128]uint16
	}
	v.size = uint32(unsafe.Sizeof(v))
	_, _, _ = procRtlGetVersion.Call(uintptr(unsafe.Pointer(&v)))
	switch {
	case v.major > 10:
		return ^uint32(0)
	case v.major < 10:
		return 0
	}
	return v.build
})

// Pid returns the process's ID.
func (p *PTY) Pid() int { return p.pid }

// Foreground returns 0: a console has no process groups in its foreground.
func (p *PTY) Foreground() int { return 0 }

// Close closes the console, which ends the processes attached to it. Read
// returns io.EOF once it wrote what it had.
func (p *PTY) Close() error {
	p.mu.Lock()
	console := p.console
	api := p.api
	p.console = 0
	p.mu.Unlock()
	if console == 0 {
		return nil
	}
	_ = p.in.Close()
	// ClosePseudoConsole waits for the output to be read on Windows
	// before 11 24H2: Read keeps reading meanwhile, until the end of the
	// output, then the pipe goes.
	go func() {
		if api != nil && api.closeFn != nil {
			_, _, _ = api.closeFn.Call(console)
		}
		_ = p.out.Close()
	}()
	return nil
}

func (p *PTY) closeSync() {
	p.mu.Lock()
	console := p.console
	api := p.api
	p.console = 0
	p.mu.Unlock()
	if console == 0 {
		return
	}
	if p.in != nil {
		_ = p.in.Close()
	}
	if api != nil && api.closeFn != nil {
		_, _, _ = api.closeFn.Call(console)
	}
	if p.out != nil {
		_ = p.out.Close()
	}
}

// Kill terminates the process if it is still running.
func (p *PTY) Kill() error {
	p.mu.Lock()
	proc := p.process
	p.mu.Unlock()
	if proc == 0 {
		return nil
	}
	return syscall.TerminateProcess(proc, 1)
}

// coord packs a COORD, which ConPTY takes by value.
func coord(cols, rows int) uintptr {
	return uintptr(uint16(max(1, min(cols, 0x7FFF)))) | uintptr(uint16(max(1, min(rows, 0x7FFF))))<<16
}

// commandLine joins a program and its arguments as the C runtime splits
// them; args[0] is the program's name.
func commandLine(path string, args []string) string {
	parts := []string{syscall.EscapeArg(path)}
	if len(args) > 1 {
		for _, a := range args[1:] {
			parts = append(parts, syscall.EscapeArg(a))
		}
	}
	return strings.Join(parts, " ")
}

// environmentBlock encodes env as CreateProcess takes it: NUL-terminated
// UTF-16 strings, then another NUL.
func environmentBlock(env []string) []uint16 {
	var b []uint16
	for _, kv := range env {
		b = append(b, utf16.Encode([]rune(kv))...)
		b = append(b, 0)
	}
	if len(b) == 0 {
		b = append(b, 0)
	}
	return append(b, 0)
}
