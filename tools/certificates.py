#!/usr/bin/env python3
"""Prepare a public firmware CA and certify device-generated P-256 keys."""

import argparse
import datetime as dt
import fcntl
import os
from pathlib import Path
import re
import ssl
import tempfile

from cryptography import x509
from cryptography.hazmat.primitives import hashes, serialization
from cryptography.hazmat.primitives.asymmetric import ec, ed25519, ed448
from cryptography.x509.oid import NameOID

UTC = dt.timezone.utc
CERT_PEM = re.compile(
    rb"\s*-----BEGIN CERTIFICATE-----\s+[A-Za-z0-9+/=\s]+"
    rb"-----END CERTIFICATE-----\s*"
)


def write_new(path, data, mode=0o644):
    """Never replace an existing identity or private key."""
    path = Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, mode)
    try:
        with os.fdopen(fd, "wb") as stream:
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
    except BaseException:
        path.unlink()
        raise


def update_info(path, data):
    path = Path(path)
    if path.exists() and path.read_bytes() == data:
        return
    path.parent.mkdir(parents=True, exist_ok=True)
    fd, name = tempfile.mkstemp(dir=path.parent)
    try:
        with os.fdopen(fd, "wb") as stream:
            stream.write(data)
        os.chmod(name, 0o644)
        os.replace(name, path)
    finally:
        if os.path.exists(name):
            os.unlink(name)


def load_ca(path):
    data = Path(path).read_bytes()
    # Embedding a combined cert/key file would disclose the CA private key.
    if CERT_PEM.fullmatch(data) is None:
        raise ValueError("CA asset must contain exactly one public CERTIFICATE PEM block")
    cert = x509.load_pem_x509_certificate(data)
    if not cert.extensions.get_extension_for_class(x509.BasicConstraints).value.ca:
        raise ValueError("certificate is not a CA (BasicConstraints CA must be true)")
    try:
        if not cert.extensions.get_extension_for_class(x509.KeyUsage).value.key_cert_sign:
            raise ValueError("CA KeyUsage does not permit certificate signing")
    except x509.ExtensionNotFound:
        pass
    now = dt.datetime.now(UTC)
    if not cert.not_valid_before_utc <= now < cert.not_valid_after_utc:
        raise ValueError("CA certificate is not currently valid; supply a valid CA explicitly")
    return cert


def public_bytes(key):
    return key.public_bytes(serialization.Encoding.DER,
                            serialization.PublicFormat.SubjectPublicKeyInfo)


def signature_hash(key):
    return None if isinstance(key, (ed25519.Ed25519PrivateKey, ed448.Ed448PrivateKey)) else hashes.SHA256()


def key_usage(ca):
    return x509.KeyUsage(digital_signature=not ca, content_commitment=False,
                         key_encipherment=False, data_encipherment=False,
                         key_agreement=False, key_cert_sign=ca, crl_sign=ca,
                         encipher_only=False, decipher_only=False)


def ensure_root(cert_path, key_path, info_path):
    cert_path, key_path = Path(cert_path), Path(key_path)
    if not cert_path.exists():
        key_path.parent.mkdir(parents=True, exist_ok=True, mode=0o700)
        # Concurrent make invocations must share the same local CA identity.
        with (key_path.parent / ".root-ca.lock").open("a") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            if not cert_path.exists():
                if key_path.exists():
                    key = serialization.load_pem_private_key(key_path.read_bytes(), password=None)
                else:
                    key = ec.generate_private_key(ec.SECP256R1())
                    write_new(key_path, key.private_bytes(
                        serialization.Encoding.PEM, serialization.PrivateFormat.PKCS8,
                        serialization.NoEncryption()), 0o600)
                now = dt.datetime.now(UTC)
                name = x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, "SiGo Local Device Root CA")])
                root = (x509.CertificateBuilder().subject_name(name).issuer_name(name)
                        .public_key(key.public_key()).serial_number(x509.random_serial_number())
                        .not_valid_before(now - dt.timedelta(minutes=5))
                        .not_valid_after(now + dt.timedelta(days=3650))
                        .add_extension(x509.BasicConstraints(ca=True, path_length=0), critical=True)
                        .add_extension(key_usage(True), critical=True)
                        .add_extension(x509.SubjectKeyIdentifier.from_public_key(key.public_key()), False)
                        .add_extension(x509.AuthorityKeyIdentifier.from_issuer_public_key(key.public_key()), False)
                        .sign(key, signature_hash(key)))
                write_new(cert_path, root.public_bytes(serialization.Encoding.PEM))
                print(f"Created local CA: {cert_path}; private key stays at {key_path}")
    cert = load_ca(cert_path)
    info = (f"Subject: {cert.subject.rfc4514_string()}\n"
            f"Issuer: {cert.issuer.rfc4514_string()}\n"
            f"Valid from: {cert.not_valid_before_utc.isoformat()}\n"
            f"Valid until: {cert.not_valid_after_utc.isoformat()}\n"
            f"Certificate SHA256 (DER): {cert.fingerprint(hashes.SHA256()).hex()}\n")
    update_info(info_path, info.encode("utf-8"))
    print(f"Validated public CA: {cert_path}")
    return cert


def issue_device(cert_path, key_path, public_path, serial, slot, output):
    cert = load_ca(cert_path)
    key = serialization.load_pem_private_key(Path(key_path).read_bytes(), password=None)
    if public_bytes(key.public_key()) != public_bytes(cert.public_key()):
        raise ValueError("CA private key does not match the supplied CA certificate")
    if re.fullmatch(r"[0-9a-fA-F]{18}", serial) is None or not 0 <= slot <= 15:
        raise ValueError("expected an 18-digit hexadecimal ATECC serial and slot 0..15")
    pub = serialization.load_pem_public_key(Path(public_path).read_bytes())
    if not isinstance(pub, ec.EllipticCurvePublicKey) or not isinstance(pub.curve, ec.SECP256R1):
        raise ValueError("device public key must use P-256")
    now = dt.datetime.now(UTC)
    identity = f"ATECC608 {serial.lower()} slot {slot}"
    leaf = (x509.CertificateBuilder()
            .subject_name(x509.Name([x509.NameAttribute(NameOID.COMMON_NAME, identity)]))
            .issuer_name(cert.subject).public_key(pub).serial_number(x509.random_serial_number())
            .not_valid_before(max(cert.not_valid_before_utc, now - dt.timedelta(minutes=5)))
            .not_valid_after(min(cert.not_valid_after_utc, now + dt.timedelta(days=365)))
            .add_extension(x509.BasicConstraints(ca=False, path_length=None), True)
            .add_extension(key_usage(False), True)
            .add_extension(x509.SubjectAlternativeName([
                x509.UniformResourceIdentifier(f"urn:atecc608:{serial.lower()}:slot:{slot}")]), False)
            .add_extension(x509.SubjectKeyIdentifier.from_public_key(pub), False)
            .add_extension(x509.AuthorityKeyIdentifier.from_issuer_public_key(cert.public_key()), False)
            .sign(key, signature_hash(key)))
    write_new(output, leaf.public_bytes(serialization.Encoding.PEM))
    print(f"Issued {output} for {identity}; device private key was not accessed")
    return leaf



def bundle_roots(source, output):
    if source is None:
        source = ssl.get_default_verify_paths().cafile
        if source is None:
            raise ValueError("no host CA bundle found; set ROOTS_SOURCE to a PEM bundle")
    data = Path(source).read_bytes()
    if re.search(rb"-----BEGIN (?!CERTIFICATE-----)", data):
        raise ValueError("root bundle must contain only public CERTIFICATE PEM blocks")
    certs = x509.load_pem_x509_certificates(data)
    if not certs:
        raise ValueError("root bundle contains no certificates")
    unique = {}
    for cert in certs:
        if not cert.extensions.get_extension_for_class(x509.BasicConstraints).value.ca:
            raise ValueError("root bundle contains a non-CA certificate")
        try:
            if not cert.extensions.get_extension_for_class(x509.KeyUsage).value.key_cert_sign:
                raise ValueError("root bundle contains a CA without certificate-signing KeyUsage")
        except x509.ExtensionNotFound:
            pass
        unique[cert.fingerprint(hashes.SHA256())] = cert
    pem = b"".join(cert.public_bytes(serialization.Encoding.PEM) for cert in unique.values())
    update_info(output, pem)
    print(f"Wrote {len(unique)} trusted CA certificates to {output} from {source} ({len(pem)} bytes)")

def main():
    parser = argparse.ArgumentParser(description=__doc__)
    commands = parser.add_subparsers(dest="command", required=True)
    for name in ("ensure-root", "issue-device"):
        command = commands.add_parser(name)
        command.add_argument("--cert", type=Path, default=Path("assets/root-ca.pem"))
        command.add_argument("--key", type=Path, default=Path("certs/private/root-ca-key.pem"))
        if name == "ensure-root":
            command.add_argument("--info", type=Path, default=Path("assets/root-ca-info.txt"))
        else:
            command.add_argument("--public-key", required=True, type=Path)
            command.add_argument("--serial", required=True)
            command.add_argument("--slot", type=int, default=0)
            command.add_argument("--out", required=True, type=Path)
    bundle = commands.add_parser("bundle-roots", help="export host or supplied public HTTPS roots")
    bundle.add_argument("--source", type=Path)
    bundle.add_argument("--out", type=Path, default=Path("assets/roots.pem"))
    args = parser.parse_args()
    try:
        if args.command == "bundle-roots":
            bundle_roots(args.source, args.out)
        elif args.command == "ensure-root":
            ensure_root(args.cert, args.key, args.info)
        else:
            issue_device(args.cert, args.key, args.public_key, args.serial, args.slot, args.out)
    except (OSError, ValueError, TypeError, x509.ExtensionNotFound) as exc:
        parser.exit(1, f"Certificate setup failed: {exc}\n")


if __name__ == "__main__":
    main()
