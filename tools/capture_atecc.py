#!/usr/bin/env python3
"""Receive-only ATECC608A diagnostics and public-key capture over UART.

This utility transmits no commands, reads no private keys, and cannot program
or lock the device. Use the display buttons to operate the provisioner.
"""

import argparse
import base64
import datetime
import json
import os
from pathlib import Path
import re
import tempfile
import time


def atomic_write(path, content):
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as stream:
        temporary = Path(stream.name)
        try:
            os.chmod(temporary, 0o600)
            stream.write(content)
            stream.flush()
            os.fsync(stream.fileno())
            os.replace(temporary, path)
        finally:
            temporary.unlink(missing_ok=True)


def public_key_pem(raw):
    if len(raw) != 64:
        raise ValueError("P-256 public key must contain X || Y (64 bytes)")
    # SubjectPublicKeyInfo: id-ecPublicKey + prime256v1 + uncompressed SEC1.
    der = bytes.fromhex("3059301306072a8648ce3d020106082a8648ce3d03010703420004") + raw
    encoded = base64.b64encode(der).decode("ascii")
    body = "\n".join(encoded[i:i + 64] for i in range(0, len(encoded), 64))
    return ("-----BEGIN PUBLIC KEY-----\n" + body + "\n-----END PUBLIC KEY-----\n").encode()


class Records:
    def __init__(self, directory):
        self.directory = Path(directory)
        self.serial = None
        self.manifest = {}

    def consume(self, line):
        fields = line.strip().split()
        if not fields or not fields[0].startswith("ATECC_"):
            return
        if fields[0] == "ATECC_DEVICE":
            if len(fields) != 2 or re.fullmatch(r"[0-9a-f]{18}", fields[1]) is None:
                raise ValueError("invalid device serial")
            self.serial = fields[1]
            self.manifest = {"serial": self.serial, "public_keys": {}}
        elif fields[0] in ("ATECC_CONFIG", "ATECC_PUBLIC_KEY"):
            if self.serial is None:
                raise ValueError("record arrived before device serial")
            device_dir = self.directory / self.serial
            device_dir.mkdir(mode=0o700, parents=True, exist_ok=True)
            if fields[0] == "ATECC_CONFIG":
                if len(fields) != 2:
                    raise ValueError("invalid config record")
                raw = bytes.fromhex(fields[1])
                if len(raw) != 128 or (raw[:4] + raw[8:13]).hex() != self.serial:
                    raise ValueError("configuration does not match this device")
                atomic_write(device_dir / "config.bin", raw)
                self.manifest.update(config_hex=raw.hex(), config_locked=raw[87] != 0x55,
                                     data_locked=raw[86] != 0x55)
            else:
                if len(fields) != 3:
                    raise ValueError("invalid public-key record")
                slot = int(fields[1])
                if not 0 <= slot < 16:
                    raise ValueError("invalid key slot")
                raw = bytes.fromhex(fields[2])
                pem = public_key_pem(raw)
                atomic_write(device_dir / f"slot-{slot}-public.pem", pem)
                self.manifest["public_keys"][str(slot)] = raw.hex()
            atomic_write(device_dir / "device.json",
                         (json.dumps(self.manifest, indent=2) + "\n").encode())


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("port", help="UART1 serial device; 115200 8N1")
    parser.add_argument("--output", type=Path, default=Path("atecc-capture"))
    parser.add_argument("--duration", type=float, default=0, help="seconds; 0 captures until Ctrl-C")
    parser.add_argument("--until-ready", action="store_true", help="stop after the next inspection report")
    args = parser.parse_args()
    import serial

    args.output.mkdir(mode=0o700, parents=True, exist_ok=True)
    records = Records(args.output)
    stamp = datetime.datetime.now().strftime("%Y%m%d-%H%M%S-%f")
    log_path = args.output / f"uart-{stamp}.log"
    deadline = time.monotonic() + args.duration if args.duration > 0 else None
    with os.fdopen(os.open(log_path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600), "wb") as log:
        with serial.Serial(args.port, 115200, timeout=0.25) as port:
            print(f"Capture ready: {log_path}", flush=True)
            pending = bytearray()
            try:
                while deadline is None or time.monotonic() < deadline:
                    data = port.read(port.in_waiting or 1)
                    if not data:
                        continue
                    log.write(data)
                    log.flush()
                    pending.extend(data)
                    while b"\n" in pending:
                        line, _, rest = pending.partition(b"\n")
                        pending[:] = rest
                        text = line.decode("utf-8", errors="replace").rstrip("\r")
                        print(text, flush=True)
                        try:
                            records.consume(text)
                        except (ValueError, IndexError) as error:
                            print(f"Capture record rejected: {error}", flush=True)
                        if args.until_ready and text.startswith("PROVISION READY:"):
                            return
                    if len(pending) > 8192:
                        print("Discarding oversized UART line", flush=True)
                        pending.clear()
            except KeyboardInterrupt:
                pass


if __name__ == "__main__":
    main()
