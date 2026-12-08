"""Run one offline Slither pass from an explorer standard JSON source bundle."""

import argparse
import json
import os
import re
import shutil
import subprocess
from pathlib import Path, PurePosixPath


def source_path(name):
    path = PurePosixPath(name)
    if (
        not name
        or path.is_absolute()
        or any(part in ("", ".", "..") for part in path.parts)
        or "\\" in name
    ):
        raise ValueError("unsafe source path: " + name)
    return path


def version_key(value):
    match = re.search(r"(\d+\.\d+\.\d+)(?:\+commit\.([0-9a-fA-F]+))?", value)
    return (match.group(1), (match.group(2) or "").lower()) if match else None


def remappings(settings):
    out = []
    for item in settings.get("remappings", []):
        item = item.split(":", 1)[-1]
        if "=" not in item:
            raise ValueError("invalid remapping")
        prefix, target = item.split("=", 1)
        if not prefix or not target or any(ch.isspace() or ord(ch) < 32 for ch in item):
            raise ValueError("invalid remapping")
        source_path(prefix.rstrip("/"))
        source_path(target.rstrip("/"))
        out.append(prefix + "=" + target)
    return out


def run(bundle, out, solc, slither, timeout):
    result = {"status": "invalid-export", "bundle": str(bundle)}
    created = False
    try:
        workspace = os.environ.get("AEON_WORKSPACE")
        if workspace:
            run_id = os.environ.get("AEON_RUN_ID", "")
            if re.fullmatch(r"run_[a-zA-Z0-9_-]+", run_id) is None:
                raise ValueError("missing or invalid Aeon Next run ID")
            allowed = Path(workspace) / "output" / "sc-audit" / "scratch" / run_id
            if not out.resolve().is_relative_to(allowed.resolve()):
                raise ValueError("output must be inside this run's audit scratch directory")
        out.mkdir(parents=True, exist_ok=False)
        created = True
        compiler_input = json.loads((bundle / "compiler-input.json").read_text())
        explorer = json.loads((bundle / "explorer.json").read_text())
        if compiler_input.get("language") != "Solidity":
            raise ValueError("export language is not Solidity")
        sources = compiler_input.get("sources")
        settings = compiler_input.get("settings")
        if (
            not isinstance(sources, dict)
            or not sources
            or not isinstance(settings, dict)
        ):
            raise ValueError("missing sources or compiler settings")
        target = source_path(explorer["file_path"])
        if target.as_posix() not in sources:
            raise ValueError("explorer target is absent from compiler input")
        expected = version_key(explorer["compiler_version"])
        if expected is None:
            raise ValueError("missing compiler version")
        result["compiler_version"] = explorer["compiler_version"]
        result["source_count"] = len(sources)
        work = out / "sources"
        work.mkdir(parents=True, exist_ok=True)
        for name, item in sources.items():
            relative = source_path(name)
            if not isinstance(item, dict) or not isinstance(item.get("content"), str):
                raise TypeError("source content is missing")
            destination = work.joinpath(*relative.parts)
            destination.parent.mkdir(parents=True, exist_ok=True)
            destination.write_text(item["content"])
        remaps = remappings(settings)
        compiler = shutil.which(solc)
        if compiler is None:
            result.update(status="compiler-unavailable", detail="solc is absent")
            return result
        version = subprocess.run(
            [compiler, "--version"],
            check=False,
            capture_output=True,
            text=True,
            timeout=10,
        )
        actual = version_key(version.stdout + version.stderr)
        if (
            actual is None
            or actual[0] != expected[0]
            or (expected[1] and actual[1] != expected[1])
        ):
            result.update(
                status="compiler-unavailable",
                detail="need "
                + explorer["compiler_version"]
                + ", found "
                + (version.stdout + version.stderr).strip()[-120:],
            )
            return result
        standard_input = dict(compiler_input)
        standard_input["settings"] = dict(settings)
        standard_input["settings"]["outputSelection"] = {
            "*": {"": ["ast"], "*": ["abi"]}
        }
        compiled = subprocess.run(
            [compiler, "--standard-json"],
            input=json.dumps(standard_input),
            check=False,
            capture_output=True,
            text=True,
            cwd=work,
            timeout=timeout,
            env={**os.environ, "FOUNDRY_FFI": "false"},
        )
        (out / "compiler-output.json").write_text(compiled.stdout)
        (out / "compiler-stderr.txt").write_text(compiled.stderr)
        payload = (
            compiled.stdout[compiled.stdout.find("{") :]
            if "{" in compiled.stdout
            else ""
        )
        compiler_output = json.loads(payload) if payload else {}
        errors = [
            e.get("formattedMessage", e.get("message", ""))
            for e in compiler_output.get("errors", [])
            if e.get("severity") == "error"
        ]
        contracts = sum(
            len(items) for items in compiler_output.get("contracts", {}).values()
        )
        result["compiled_contracts"] = contracts
        if compiled.returncode or errors or not contracts:
            result.update(
                status="compile-fail",
                detail="; ".join(errors)[:500]
                or compiled.stderr[-500:]
                or "zero contracts compiled",
            )
            return result
        analyzer = shutil.which(slither)
        if analyzer is None:
            result.update(
                status="slither-unavailable", detail="solc compiled, Slither is absent"
            )
            return result
        args = []
        if settings.get("viaIR"):
            args.append("--via-ir")
        optimizer = settings.get("optimizer", {})
        if not isinstance(optimizer, dict):
            raise TypeError("invalid optimizer settings")
        if optimizer.get("enabled"):
            runs = optimizer.get("runs", 200)
            if (
                not isinstance(runs, int)
                or isinstance(runs, bool)
                or not 0 <= runs <= 100000000
            ):
                raise ValueError("invalid optimizer runs")
            args.append("--optimize")
            args.extend(["--optimize-runs", str(runs)])
        evm_version = settings.get("evmVersion", "")
        if evm_version:
            if (
                not isinstance(evm_version, str)
                or re.fullmatch(r"[a-zA-Z0-9]+", evm_version) is None
            ):
                raise ValueError("invalid EVM version")
            args.extend(["--evm-version", evm_version])
        args.extend(["--base-path", "."])
        command = [
            analyzer,
            str(target),
            "--solc",
            compiler,
            "--solc-args",
            " ".join(args),
            "--json",
            str(out / "slither.json"),
            "--exclude-informational",
            "--exclude-low",
        ]
        if remaps:
            command.extend(["--solc-remaps", " ".join(remaps)])
        analyzed = subprocess.run(
            command,
            check=False,
            capture_output=True,
            text=True,
            cwd=work,
            timeout=timeout,
            env={**os.environ, "FOUNDRY_FFI": "false"},
        )
        (out / "slither-stdout.txt").write_text(analyzed.stdout)
        (out / "slither-stderr.txt").write_text(analyzed.stderr)
        try:
            slither_output = json.loads((out / "slither.json").read_text())
        except (OSError, json.JSONDecodeError):
            slither_output = {}
        result["slither_exit_code"] = analyzed.returncode
        if (
            not slither_output.get("success")
            or "No contract was analyzed" in analyzed.stderr
        ):
            result.update(
                status="slither-fail",
                detail=analyzed.stderr[-500:]
                or analyzed.stdout[-500:]
                or "Slither did not complete",
            )
            return result
        result["detector_count"] = len(
            slither_output.get("results", {}).get("detectors", [])
        )
        result["status"] = "analyzed"
        return result
    except (KeyError, TypeError, ValueError, OSError, subprocess.TimeoutExpired) as exc:
        result["detail"] = str(exc)[:500]
        return result
    finally:
        if created:
            (out / "summary.json").write_text(json.dumps(result, indent=2) + "\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("bundle", type=Path)
    parser.add_argument("out", type=Path)
    parser.add_argument("--solc", default="solc")
    parser.add_argument("--slither", default="slither")
    parser.add_argument("--timeout", type=int, default=120)
    args = parser.parse_args()
    result = run(args.bundle, args.out, args.solc, args.slither, args.timeout)
    print(json.dumps(result))


if __name__ == "__main__":
    main()
