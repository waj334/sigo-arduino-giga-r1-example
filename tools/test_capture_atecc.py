import json
from pathlib import Path
import tempfile
import unittest

from capture_atecc import Records, public_key_pem


class CaptureTests(unittest.TestCase):
    def test_captures_config_and_public_key(self):
        with tempfile.TemporaryDirectory() as directory:
            serial = "0123456789abcdefee"
            raw = bytearray(128)
            raw[:4], raw[8:13] = bytes.fromhex(serial[:8]), bytes.fromhex(serial[8:])
            raw[86], raw[87] = 0x55, 0x55
            records = Records(directory)
            records.consume(f"ATECC_DEVICE {serial}")
            records.consume(f"ATECC_CONFIG {raw.hex()}")
            # Standard P-256 generator point; an actual valid public key.
            pub = bytes.fromhex("6b17d1f2e12c4247f8bce6e563a440f277037d812deb33a0f4a13945d898c296"
                                "4fe342e2fe1a7f9b8ee7eb4a7c0f9e162bce33576b315ececbb6406837bf51f5")
            records.consume(f"ATECC_PUBLIC_KEY 0 {pub.hex()}")
            target = Path(directory) / serial
            self.assertEqual((target / "config.bin").read_bytes(), raw)
            manifest = json.loads((target / "device.json").read_text())
            self.assertFalse(manifest["config_locked"])
            self.assertFalse(manifest["data_locked"])
            self.assertEqual(manifest["public_keys"]["0"], pub.hex())
            from cryptography.hazmat.primitives.serialization import load_pem_public_key
            key = load_pem_public_key((target / "slot-0-public.pem").read_bytes())
            self.assertEqual(key.public_numbers().x, int.from_bytes(pub[:32], "big"))
            self.assertEqual((target / "device.json").stat().st_mode & 0o777, 0o600)

    def test_invalid_records_are_rejected(self):
        with tempfile.TemporaryDirectory() as directory:
            records = Records(directory)
            with self.assertRaises(ValueError):
                records.consume("ATECC_DEVICE ../../escape")
            with self.assertRaises(ValueError):
                records.consume("ATECC_PUBLIC_KEY 0 " + "00" * 64)
            records.consume("ATECC_DEVICE 0123456789abcdefee")
            for line in ("ATECC_CONFIG 00", "ATECC_PUBLIC_KEY 16 " + "00" * 64,
                         "ATECC_PUBLIC_KEY 0 00"):
                with self.assertRaises(ValueError):
                    records.consume(line)
            self.assertEqual(list(Path(directory).rglob("*.pem")), [])

    def test_pem_requires_complete_key(self):
        with self.assertRaises(ValueError):
            public_key_pem(bytes(32))


if __name__ == "__main__":
    unittest.main()
