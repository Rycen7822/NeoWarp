//go:build windows

package novt

import (
	"path/filepath"
	"runtime"
	"sync"
	"syscall"
	"unicode/utf16"
	"unsafe"

	"github.com/Rycen7822/NeoWarp/internal/workspace"
)

var (
	modKernel32Watch        = syscall.NewLazyDLL("kernel32.dll")
	procCreateEventW        = modKernel32Watch.NewProc("CreateEventW")
	procSetEvent            = modKernel32Watch.NewProc("SetEvent")
	procResetEvent          = modKernel32Watch.NewProc("ResetEvent")
	procWaitForMultipleObjs = modKernel32Watch.NewProc("WaitForMultipleObjects")
	procGetOverlappedResult = modKernel32Watch.NewProc("GetOverlappedResult")
	procCancelIoEx          = modKernel32Watch.NewProc("CancelIoEx")
)

const (
	winNotifyFilter = syscall.FILE_NOTIFY_CHANGE_FILE_NAME |
		syscall.FILE_NOTIFY_CHANGE_DIR_NAME |
		syscall.FILE_NOTIFY_CHANGE_SIZE |
		syscall.FILE_NOTIFY_CHANGE_LAST_WRITE |
		syscall.FILE_NOTIFY_CHANGE_CREATION

	winWaitObject0     = 0x00000000
	winWaitObject1     = 0x00000001
	winInfinite        = 0xFFFFFFFF
	errorNotifyEnumDir = syscall.Errno(1022)
)

type windowsDirWatcher struct {
	handle    syscall.Handle
	ioEvent   syscall.Handle
	stopEvent syscall.Handle
	subtree   bool

	events chan rawWatchEvent
	done   chan struct{}
	once   sync.Once
}

func startOSWatcher(
	root string,
	scope workspace.WatchScope,
	_ *ignoreMatcher,
	_ int,
) (osWatcher, error) {
	pathPtr, err := syscall.UTF16PtrFromString(root)
	if err != nil {
		return nil, formatWatchError("watch utf16", err)
	}
	handle, err := syscall.CreateFile(
		pathPtr,
		syscall.FILE_LIST_DIRECTORY,
		syscall.FILE_SHARE_READ|syscall.FILE_SHARE_WRITE|syscall.FILE_SHARE_DELETE,
		nil,
		syscall.OPEN_EXISTING,
		syscall.FILE_FLAG_BACKUP_SEMANTICS|syscall.FILE_FLAG_OVERLAPPED,
		0,
	)
	if err != nil {
		return nil, formatWatchError("CreateFile", err)
	}

	ioEv, err := createManualResetEvent()
	if err != nil {
		_ = syscall.CloseHandle(handle)
		return nil, formatWatchError("CreateEvent(io)", err)
	}
	stopEv, err := createManualResetEvent()
	if err != nil {
		_ = syscall.CloseHandle(ioEv)
		_ = syscall.CloseHandle(handle)
		return nil, formatWatchError("CreateEvent(stop)", err)
	}

	w := &windowsDirWatcher{
		handle:    handle,
		ioEvent:   ioEv,
		stopEvent: stopEv,
		subtree:   scope == workspace.WatchRepository,
		events:    make(chan rawWatchEvent, 128),
		done:      make(chan struct{}),
	}

	// Arm the first ReadDirectoryChanges call before returning so no immediate
	// filesystem mutations after watch.start can race ahead of kernel registration.
	armed := make(chan error, 1)
	go w.loop(armed)
	if err := <-armed; err != nil {
		_ = w.Close()
		return nil, err
	}
	return w, nil
}

func (w *windowsDirWatcher) Events() <-chan rawWatchEvent { return w.events }

func (w *windowsDirWatcher) Close() error {
	w.once.Do(func() {
		_, _, _ = procSetEvent.Call(uintptr(w.stopEvent))
		<-w.done
		_ = syscall.CloseHandle(w.handle)
		_ = syscall.CloseHandle(w.ioEvent)
		_ = syscall.CloseHandle(w.stopEvent)
	})
	return nil
}

func (w *windowsDirWatcher) loop(armed chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(w.done)
	defer close(w.events)

	buf := make([]byte, 64*1024)
	handles := [2]syscall.Handle{w.ioEvent, w.stopEvent}
	first := true
	signalArmed := func(err error) {
		if first {
			first = false
			armed <- err
		}
	}

	for {
		_, _, _ = procResetEvent.Call(uintptr(w.ioEvent))
		var ov syscall.Overlapped
		ov.HEvent = w.ioEvent

		err := syscall.ReadDirectoryChanges(
			w.handle,
			&buf[0],
			uint32(len(buf)),
			w.subtree,
			winNotifyFilter,
			nil,
			&ov,
			0,
		)
		if err != nil && err != syscall.ERROR_IO_PENDING {
			if err == errorNotifyEnumDir {
				signalArmed(nil)
				w.emit(rawWatchEvent{overflow: true})
				continue
			}
			signalArmed(formatWatchError("ReadDirectoryChanges", err))
			w.emit(rawWatchEvent{err: err})
			return
		}
		signalArmed(nil)

		res, _, waitErr := procWaitForMultipleObjs.Call(
			2,
			uintptr(unsafe.Pointer(&handles[0])),
			0,
			winInfinite,
		)
		if res == winWaitObject1 {
			_, _, _ = procCancelIoEx.Call(uintptr(w.handle), uintptr(unsafe.Pointer(&ov)))
			var ignored uint32
			_, _, _ = procGetOverlappedResult.Call(
				uintptr(w.handle),
				uintptr(unsafe.Pointer(&ov)),
				uintptr(unsafe.Pointer(&ignored)),
				1,
			)
			return
		}
		if res != winWaitObject0 {
			w.emit(rawWatchEvent{err: waitErr})
			return
		}

		var transferred uint32
		r1, _, ovErr := procGetOverlappedResult.Call(
			uintptr(w.handle),
			uintptr(unsafe.Pointer(&ov)),
			uintptr(unsafe.Pointer(&transferred)),
			1,
		)
		if r1 == 0 {
			if ovErr == errorNotifyEnumDir {
				w.emit(rawWatchEvent{overflow: true})
				continue
			}
			if ovErr == syscall.ERROR_OPERATION_ABORTED {
				return
			}
			w.emit(rawWatchEvent{err: ovErr})
			return
		}
		if transferred == 0 {
			w.emit(rawWatchEvent{overflow: true})
			continue
		}
		w.parseNotifications(buf[:transferred])
	}
}

func (w *windowsDirWatcher) parseNotifications(data []byte) {
	offset := 0
	for offset+12 <= len(data) {
		info := (*syscall.FileNotifyInformation)(unsafe.Pointer(&data[offset]))
		nameBytes := int(info.FileNameLength)
		nameStart := offset + 12
		if nameStart+nameBytes <= len(data) && nameBytes > 0 {
			u16Len := nameBytes / 2
			u16 := unsafe.Slice((*uint16)(unsafe.Pointer(&data[nameStart])), u16Len)
			rel := filepath.ToSlash(string(utf16.Decode(u16)))
			w.emit(rawWatchEvent{relPath: rel})
		}
		if info.NextEntryOffset == 0 {
			break
		}
		offset += int(info.NextEntryOffset)
	}
}

func (w *windowsDirWatcher) emit(ev rawWatchEvent) {
	select {
	case w.events <- ev:
	default:
		select {
		case w.events <- rawWatchEvent{overflow: true}:
		default:
		}
	}
}

func createManualResetEvent() (syscall.Handle, error) {
	r1, _, err := procCreateEventW.Call(0, 1, 0, 0)
	if r1 == 0 {
		return 0, err
	}
	return syscall.Handle(r1), nil
}
