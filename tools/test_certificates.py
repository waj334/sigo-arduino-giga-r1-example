import concurrent.futures
import contextlib
import datetime as dt
import io
from pathlib import Path
import stat
import subprocess
import sys
import tempfile
import unittest

from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec
from cryptography.x509.oid import NameOID

import certificates as ca


class CertificateTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.addCleanup(self.temp.cleanup)
        self.root = Path(self.temp.name)
        self.cert = self.root / "assets/root-ca.pem"
        self.key = self.root / "private/root-ca-key.pem"
        self.info = self.root / "assets/root-ca-info.txt"

    def ensure(self):
        with contextlib.redirect_stdout(io.StringIO()):
            return ca.ensure_root(self.cert, self.key, self.info)

    def make_cert(self, key, *, is_ca=True, expired=False):
        now = dt.datetime.now(ca.UTC)
        name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, "Supplied CA")])
        return (x509.CertificateBuilder().subject_name(name).issuer_name(name)
                .public_key(key.public_key()).serial_number(1)
                .not_valid_before(now - dt.timedelta(days=2))
                .not_valid_after(now + dt.timedelta(days=-1 if expired else 30))
                .add_extension(x509.BasicConstraints(ca=is_ca, path_length=None), True)
                .sign(key, hashes.SHA256()).public_bytes(serialization.Encoding.PEM))

    def test_generation_permissions_identity_and_idempotence(self):
        cert = self.ensure()
        key = serialization.load_pem_private_key(self.key.read_bytes(), None)
        cert.verify_directly_issued_by(cert)
        self.assertEqual(ca.public_bytes(key.public_key()), ca.public_bytes(cert.public_key()))
        self.assertEqual(stat.S_IMODE(self.key.stat().st_mode), 0o600)
        self.assertEqual(stat.S_IMODE(self.key.parent.stat().st_mode), 0o700)
        self.assertTrue(cert.extensions.get_extension_for_class(x509.KeyUsage).value.key_cert_sign)
        before = [(p.read_bytes(), p.stat().st_mtime_ns) for p in (self.cert, self.key, self.info)]
        self.ensure()
        self.assertEqual(before, [(p.read_bytes(), p.stat().st_mtime_ns)
                                  for p in (self.cert, self.key, self.info)])

    def test_supplied_ca_preserved_without_creating_key(self):
        original = self.make_cert(ec.generate_private_key(ec.SECP256R1())).replace(b"\n", b"\r\n")
        self.cert.parent.mkdir()
        self.cert.write_bytes(original)
        self.ensure()
        self.assertEqual(original, self.cert.read_bytes())
        self.assertFalse(self.key.parent.exists())

    def test_reject_bad_supplied_assets_without_replacing(self):
        key = ec.generate_private_key(ec.SECP256R1())
        private = key.private_bytes(serialization.Encoding.PEM,
                                   serialization.PrivateFormat.PKCS8, serialization.NoEncryption())
        self.cert.parent.mkdir()
        for data in (b"broken", self.make_cert(key, is_ca=False),
                     self.make_cert(key, expired=True), self.make_cert(key) + private,
                     self.make_cert(key) * 2):
            with self.subTest(data=data[:30]):
                self.cert.write_bytes(data)
                with self.assertRaises((ValueError, x509.ExtensionNotFound)):
                    self.ensure()
                self.assertEqual(data, self.cert.read_bytes())
                self.assertFalse(self.key.exists())

    def test_existing_key_reused_and_bad_key_not_replaced(self):
        self.ensure()
        key_bytes = self.key.read_bytes()
        self.cert.unlink()
        self.ensure()
        self.assertEqual(key_bytes, self.key.read_bytes())
        self.cert.unlink()
        self.key.write_bytes(b"bad key")
        with self.assertRaises(ValueError):
            self.ensure()
        self.assertEqual(b"bad key", self.key.read_bytes())
        self.assertFalse(self.cert.exists())

    def test_concurrent_builds_share_one_ca(self):
        command = [sys.executable, str(Path(ca.__file__)), "ensure-root",
                   "--cert", str(self.cert), "--key", str(self.key), "--info", str(self.info)]
        with concurrent.futures.ThreadPoolExecutor(max_workers=4) as pool:
            results = list(pool.map(lambda _: subprocess.run(command, capture_output=True), range(4)))
        for result in results:
            self.assertEqual(result.returncode, 0, result.stderr.decode())
        cert = ca.load_ca(self.cert)
        cert.verify_directly_issued_by(cert)

    def test_issue_device_chain_and_error_paths(self):
        root = self.ensure()
        device_key = ec.generate_private_key(ec.SECP256R1())
        pub = self.root / "slot-0-public.pem"
        pub.write_bytes(device_key.public_key().public_bytes(
            serialization.Encoding.PEM, serialization.PublicFormat.SubjectPublicKeyInfo))
        out = self.root / "device.pem"

        def issue(**overrides):
            args = dict(cert_path=self.cert, key_path=self.key, public_path=pub,
                        serial="0123badfc92d6306ee", slot=0, output=out)
            args.update(overrides)
            with contextlib.redirect_stdout(io.StringIO()):
                return ca.issue_device(**args)

        leaf = issue()
        leaf.verify_directly_issued_by(root)
        self.assertEqual(ca.public_bytes(device_key.public_key()), ca.public_bytes(leaf.public_key()))
        self.assertLessEqual(leaf.not_valid_after_utc, root.not_valid_after_utc)
        self.assertFalse(leaf.extensions.get_extension_for_class(x509.BasicConstraints).value.ca)
        self.assertTrue(leaf.extensions.get_extension_for_class(x509.KeyUsage).value.digital_signature)
        checked = subprocess.run(["openssl", "verify", "-CAfile", str(self.cert), str(out)],
                                 capture_output=True)
        self.assertEqual(checked.returncode, 0, checked.stderr.decode())
        original = out.read_bytes()
        with self.assertRaises(FileExistsError):
            issue()
        self.assertEqual(original, out.read_bytes())
        wrong_key = self.root / "wrong-key.pem"
        wrong_key.write_bytes(device_key.private_bytes(serialization.Encoding.PEM,
                              serialization.PrivateFormat.PKCS8, serialization.NoEncryption()))
        for kwargs in ({"key_path": wrong_key}, {"serial": "invalid"}, {"slot": 16},
                       {"key_path": self.root / "missing-key"}):
            with self.assertRaises((ValueError, FileNotFoundError)):
                issue(**kwargs)
        pub.write_bytes(ec.generate_private_key(ec.SECP384R1()).public_key().public_bytes(
            serialization.Encoding.PEM, serialization.PublicFormat.SubjectPublicKeyInfo))
        with self.assertRaisesRegex(ValueError, "P-256"):
            issue()


if __name__ == "__main__":
    unittest.main()
