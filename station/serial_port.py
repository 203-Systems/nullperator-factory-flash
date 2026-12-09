"""Glitch-free serial transport that never pulses DTR/RTS reset on ESP32-S3 USB-Serial/JTAG."""
import errno
import os
import platform
import select
import time


class FactorySerialPort:
    """Opens USB-Serial/JTAG cleanly without triggering USB_UART_CHIP_RESET."""

    def __init__(self, port: str, baudrate: int = 115200):
        self.port = port
        self.baudrate = baudrate
        self._fd: int | None = None
        self._pyserial = None
        self._open()

    def _open(self) -> None:
        if platform.system() != "Windows":
            import fcntl
            import struct
            import termios

            fd = os.open(self.port, os.O_RDWR | os.O_NOCTTY | os.O_NONBLOCK)
            try:
                # Configure raw 115200 8N1 without HUPCL so close() doesn't drop DTR either.
                attrs = termios.tcgetattr(fd)
                attrs[0] = 0  # iflag
                attrs[1] = 0  # oflag
                attrs[2] = (attrs[2] & ~(termios.CSIZE | termios.PARENB | termios.CSTOPB | termios.HUPCL | getattr(termios, "CRTSCTS", 0))) | termios.CS8 | termios.CLOCAL | termios.CREAD
                attrs[3] = 0  # lflag
                speed = getattr(termios, f"B{self.baudrate}", termios.B115200)
                attrs[4] = speed
                attrs[5] = speed
                attrs[6][termios.VMIN] = 0
                attrs[6][termios.VTIME] = 0
                termios.tcsetattr(fd, termios.TCSANOW, attrs)

                # Clear DTR and RTS ATOMICALLY in one ioctl so ESP32-S3 never sees DTR=0, RTS=1.
                TIOCMGET = getattr(termios, "TIOCMGET", 0x4004746A)
                TIOCMBIC = getattr(termios, "TIOCMBIC", 0x8004746B)
                TIOCM_DTR = getattr(termios, "TIOCM_DTR", 0x002)
                TIOCM_RTS = getattr(termios, "TIOCM_RTS", 0x004)
                try:
                    raw = fcntl.ioctl(fd, TIOCMGET, struct.pack("I", 0))
                    bits = struct.unpack("I", raw)[0]
                    both = bits & (TIOCM_DTR | TIOCM_RTS)
                    if both:
                        fcntl.ioctl(fd, TIOCMBIC, struct.pack("I", both))
                except OSError:
                    pass
                self._fd = fd
            except Exception:
                os.close(fd)
                raise
        else:
            import serial

            ser = serial.serial_for_url(
                self.port,
                baudrate=self.baudrate,
                timeout=0.08,
                write_timeout=0.5,
                dsrdtr=False,
                rtscts=False,
                do_not_open=True,
            )
            ser.dtr = False
            ser.rts = False
            ser.open()
            self._pyserial = ser

    def write(self, data: bytes) -> None:
        if self._fd is not None:
            view = memoryview(data)
            written = 0
            deadline = time.monotonic() + 0.5
            while written < len(data):
                try:
                    n = os.write(self._fd, view[written:])
                    if n > 0:
                        written += n
                except BlockingIOError:
                    if time.monotonic() >= deadline:
                        raise TimeoutError("serial write timeout")
                    time.sleep(0.005)
        elif self._pyserial is not None:
            self._pyserial.write(data)

    def read(self, max_bytes: int = 4096, timeout: float = 0.08) -> bytes:
        if self._fd is not None:
            ready, _, _ = select.select([self._fd], [], [], timeout)
            if not ready:
                return b""
            try:
                data = os.read(self._fd, max_bytes)
                if data == b"":
                    raise OSError(errno.ENXIO, "serial EOF / disconnected")
                return data
            except BlockingIOError:
                return b""
        if self._pyserial is not None:
            return self._pyserial.read(max_bytes)
        return b""

    def close(self) -> None:
        if self._fd is not None:
            fd = self._fd
            self._fd = None
            try:
                os.close(fd)
            except OSError:
                pass
        if self._pyserial is not None:
            ser = self._pyserial
            self._pyserial = None
            try:
                ser.close()
            except Exception:
                pass

    def __enter__(self) -> "FactorySerialPort":
        return self

    def __exit__(self, *_exc) -> None:
        self.close()
