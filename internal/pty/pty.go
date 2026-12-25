//go:build linux

package pty

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"unsafe"
)

// Linux x86_64/arm64 PTY and termios ioctl constants.
const (
	ioctlTIOCSPTLCK = 0x40045431
	ioctlTIOCGPTN   = 0x80045430
	ioctlTIOCGWINSZ = 0x5413
	ioctlTIOCSWINSZ = 0x5414
	ioctlTCGETS     = 0x5401
	ioctlTCSETS     = 0x5402
)

type winsize struct {
	Row    uint16
	Col    uint16
	Xpixel uint16
	Ypixel uint16
}

// Termios mirrors syscall.Termios for saving/restoring TTY state.
type Termios = syscall.Termios

// Open allocates a new Linux PTY master/slave pair via /dev/ptmx.
// The master is opened with O_NONBLOCK so Go's runtime poller manages it and
// master.Close() immediately unblocks concurrent Read calls.
func Open() (master, slave *os.File, err error) {
	mfd, err := syscall.Open("/dev/ptmx", syscall.O_RDWR|syscall.O_CLOEXEC|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("pty: open /dev/ptmx: %w", err)
	}
	master = os.NewFile(uintptr(mfd), "/dev/ptmx")

	raw, err := master.SyscallConn()
	if err != nil {
		_ = master.Close()
		return nil, nil, fmt.Errorf("pty: syscall conn: %w", err)
	}

	var ptyno uint32
	var ioctlErr error
	if cerr := raw.Control(func(fd uintptr) {
		var unlock int32
		if err := ioctl(fd, ioctlTIOCSPTLCK, uintptr(unsafe.Pointer(&unlock))); err != nil {
			ioctlErr = fmt.Errorf("pty: unlock pts: %w", err)
			return
		}
		if err := ioctl(fd, ioctlTIOCGPTN, uintptr(unsafe.Pointer(&ptyno))); err != nil {
			ioctlErr = fmt.Errorf("pty: get pts number: %w", err)
			return
		}
	}); cerr != nil {
		_ = master.Close()
		return nil, nil, fmt.Errorf("pty: control: %w", cerr)
	}
	if ioctlErr != nil {
		_ = master.Close()
		return nil, nil, ioctlErr
	}

	slavePath := fmt.Sprintf("/dev/pts/%d", ptyno)
	sfd, err := syscall.Open(slavePath, syscall.O_RDWR|syscall.O_NOCTTY|syscall.O_CLOEXEC, 0)
	if err != nil {
		_ = master.Close()
		return nil, nil, fmt.Errorf("pty: open %s: %w", slavePath, err)
	}
	slave = os.NewFile(uintptr(sfd), slavePath)
	return master, slave, nil
}

// SetSize updates the terminal window dimensions (columns x rows) on a PTY master
// without switching the file back to blocking mode.
func SetSize(master *os.File, cols, rows uint16) error {
	if master == nil {
		return fmt.Errorf("pty: nil master file")
	}
	if cols == 0 {
		cols = 80
	}
	if rows == 0 {
		rows = 24
	}
	ws := winsize{Row: rows, Col: cols}
	raw, err := master.SyscallConn()
	if err != nil {
		return err
	}
	var ioctlErr error
	if cerr := raw.Control(func(fd uintptr) {
		ioctlErr = ioctl(fd, ioctlTIOCSWINSZ, uintptr(unsafe.Pointer(&ws)))
	}); cerr != nil {
		return cerr
	}
	return ioctlErr
}

// GetSize reads the current terminal window dimensions of fd.
func GetSize(fd uintptr) (cols, rows uint16, err error) {
	var ws winsize
	if err := ioctl(fd, ioctlTIOCGWINSZ, uintptr(unsafe.Pointer(&ws))); err != nil {
		return 0, 0, err
	}
	return ws.Col, ws.Row, nil
}

// Start opens a PTY, sets initial window size, attaches cmd to the slave as its
// controlling terminal, starts cmd, and returns the master file descriptor.
func Start(cmd *exec.Cmd, cols, rows uint16) (*os.File, error) {
	master, slave, err := Open()
	if err != nil {
		return nil, err
	}
	if cols > 0 && rows > 0 {
		_ = SetSize(master, cols, rows)
	}

	cmd.Stdin = slave
	cmd.Stdout = slave
	cmd.Stderr = slave
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Setsid = true
	cmd.SysProcAttr.Setctty = true
	cmd.SysProcAttr.Ctty = 0

	if err := cmd.Start(); err != nil {
		_ = slave.Close()
		_ = master.Close()
		return nil, err
	}
	// Parent no longer needs the slave end once the child has inherited it.
	_ = slave.Close()
	return master, nil
}

// IsTerminal reports whether fd is attached to a TTY.
func IsTerminal(fd uintptr) bool {
	var t syscall.Termios
	return ioctl(fd, ioctlTCGETS, uintptr(unsafe.Pointer(&t))) == nil
}

// MakeRaw puts the terminal attached to fd into raw mode and returns its previous state.
func MakeRaw(fd uintptr) (*Termios, error) {
	var orig syscall.Termios
	if err := ioctl(fd, ioctlTCGETS, uintptr(unsafe.Pointer(&orig))); err != nil {
		return nil, err
	}
	raw := orig
	raw.Iflag &^= syscall.IGNBRK | syscall.BRKINT | syscall.PARMRK | syscall.ISTRIP |
		syscall.INLCR | syscall.IGNCR | syscall.ICRNL | syscall.IXON
	raw.Oflag &^= syscall.OPOST
	raw.Lflag &^= syscall.ECHO | syscall.ECHONL | syscall.ICANON | syscall.ISIG | syscall.IEXTEN
	raw.Cflag &^= syscall.CSIZE | syscall.PARENB
	raw.Cflag |= syscall.CS8
	raw.Cc[syscall.VMIN] = 1
	raw.Cc[syscall.VTIME] = 0

	if err := ioctl(fd, ioctlTCSETS, uintptr(unsafe.Pointer(&raw))); err != nil {
		return nil, err
	}
	return &orig, nil
}

// Restore restores a terminal's termios state previously captured by MakeRaw.
func Restore(fd uintptr, state *Termios) error {
	if state == nil {
		return nil
	}
	return ioctl(fd, ioctlTCSETS, uintptr(unsafe.Pointer(state)))
}

func ioctl(fd, req, arg uintptr) error {
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, fd, req, arg)
	if errno != 0 {
		return errno
	}
	return nil
}
