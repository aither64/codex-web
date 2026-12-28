#!/usr/bin/env python3
"""Refresh immutable utility catalogs from the selected codex-rs source."""

import argparse
import hashlib
import json
from pathlib import Path


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--source", required=True, type=Path, help="selected codex-rs source")
    parser.add_argument("--version", required=True,
                        choices=("0.163.0", "0.164.0", "0.165.0", "0.172.0", "0.174.0", "0.175.0", "0.177.3", "0.180.0"),
                        help="strict 0.163.0 or prompted 0.164.0/0.165.0/0.172.0/0.174.0/0.175.0/0.177.3/0.180.0 catalogs")
    args = parser.parse_args()
    original = (args.source / "models-manager/models.json").read_bytes()
    catalog = json.loads(original)
    models = [model for model in catalog["models"] if model["slug"] == "gpt-6-luna"]
    if len(models) != 1 or models[0].get("tool_mode") != "code_mode_only":
        raise SystemExit("selected source has an unsupported Luna profile; inspect it first")
    luna = models[0]
    luna["tool_mode"] = "direct"
    luna["experimental_supported_tools"] = []
    luna["use_responses_lite"] = False
    derived = (json.dumps({"models": [luna]}, ensure_ascii=False, indent=2) + "\n").encode()
    original_hash = hashlib.sha256(original).hexdigest()
    derived_hash = hashlib.sha256(derived).hexdigest()
    root = Path(__file__).resolve().parents[3]
    full_path = root / "codex/testdata/ephemeral-models.json"
    luna_path = root / "codex/ephemeral_luna_models.json"
    if args.version in ("0.172.0", "0.174.0", "0.175.0", "0.177.3", "0.180.0"):
        if args.version in ("0.177.3", "0.180.0"):
            size = 738512
            full_hash = "46a084eb29fd60c0c70794695f30cf0a427f02622e5c5888001bd010de64d8cb"
            luna_hash = "6ee3502083c2d11d597e370823db0ea850a77c56b621d9ea07fff7e87214814a"
            luna_path = root / "codex/ephemeral_luna_models_0177.json"
        else:
            size = 667893
            full_hash = "d50b6749506d97e5f334dbabcb666eb1689f423cf3e88cfabdcf3c536b873068"
            luna_hash = "8e13505e9735049a6fd25579d30525bb8c3a1d016b00d9a0cdf98d804fa579b8"
            luna_path = root / "codex/ephemeral_luna_models_0172.json"
        if (len(original), original_hash, len(derived), derived_hash) != (size, full_hash, 62432, luna_hash):
            raise SystemExit(f"{args.version} catalogs differ from reviewed source; inspect compatibility first")
        if args.version in ("0.172.0", "0.177.3"):
            luna_path.write_bytes(derived)
        elif luna_path.read_bytes() != derived:
            raise SystemExit(f"{args.version} Luna differs from the retained {luna_path.name} resource")
    elif args.version == "0.165.0":
        # 0.165 adds Terra to the full catalog; every retained model is unchanged.
        old = json.loads(full_path.read_bytes())
        old_models = {model["slug"]: model for model in old["models"]}
        new_models = {model["slug"]: model for model in json.loads(original)["models"]}
        if (original_hash != "1384625c0b6b3e67d3c60da29becea2b017f2c283fc1e2d05b8edafb4698eb10"
                or set(new_models) - set(old_models) != {"gpt-6.1-terra"}
                or any(new_models.get(key) != model for key, model in old_models.items())
                or luna_path.read_bytes() != derived):
            raise SystemExit("0.165 catalog differs from reviewed source; inspect compatibility first")
    elif args.version == "0.164.0":
        # Both supported contracts share these exact bytes. Do not overwrite
        # strict fixtures merely to make a selected release validate.
        if full_path.read_bytes() != original or luna_path.read_bytes() != derived:
            raise SystemExit("0.164 catalogs differ from strict resources; inspect compatibility first")
    else:
        full_path.write_bytes(original)
        luna_path.write_bytes(derived)
    provenance = root / "codex/testdata/ephemeral-models.provenance"
    if args.version == "0.163.0":
        provenance.write_text(
            "Full unchanged Codex 0.163.0 codex-rs/models-manager/models.json.\n"
            "Source selected by the runtime locked Codex input.\n"
            f"{len(original)} bytes; SHA-256\n{original_hash}\n"
            "Used for hermetic public helper preflight, with no metadata reductions.\n"
        )
    elif args.version in ("0.172.0", "0.174.0", "0.175.0", "0.177.3", "0.180.0"):
        provenance = root / f"codex/testdata/prompted-ephemeral-models-{args.version[:5]}.provenance"
        tag = f"rust-v{args.version}"
        commit = {
            "0.172.0": "3d86e43b075adeba2193ec5c22ac92f55afd82e6",
            "0.174.0": "2d42293d1d32079068f1e4ed8aa70fdbf146ec01",
            "0.175.0": "e238de1bcd1053af0d24da373a37391f5dd4df63",
            "0.177.3": "58a34cdec07973026e933ce8ee6d436df11d22b9",
            "0.180.0": "cc8ab2ea5654c15673ca3095fee461c88429a0c3",
        }[args.version]
        provenance.write_text(
            f"Upstream Codex {tag}, commit\n"
            f"{commit}.\n"
            "Source: codex-rs/models-manager/models.json (full catalog not copied).\n"
            f"{len(original)} bytes; SHA-256 {original_hash}\n"
            f"Derived resource: codex/{luna_path.name}.\n"
            f"{len(derived)} bytes; SHA-256 {derived_hash}\n"
            "Select only gpt-6-luna and change only tool_mode=direct,\n"
            "experimental_supported_tools=[] and use_responses_lite=false.\n"
            "All other selected-source Luna metadata and formatting are retained.\n"
            + ("The bytes are identical to the reviewed 0.172 source and reuse its resource.\n"
               if args.version in ("0.174.0", "0.175.0") else "") +
            ("The bytes are identical to the reviewed 0.177.3 source and reuse its resource.\n"
               if args.version == "0.180.0" else "") +
            "Old strict and prompted resources/provenance remain unchanged.\n"
            "This records source compatibility, not native acceptance, model\n"
            "availability or tool-effect isolation. The consuming runtime must\n"
            "verify its exact executable and complete separate native checks.\n"
        )
    else:
        provenance = root / "codex/testdata/prompted-ephemeral-models.provenance"
        if args.version == "0.165.0":
            provenance = root / "codex/testdata/prompted-ephemeral-models-0.165.provenance"
        provenance.write_text(
            f"Raw Codex {args.version} codex-rs/models-manager/models.json.\n" +
            ("Full catalog adds only gpt-6.1-terra to the retained 0.163/0.164 models.\n"
             if args.version == "0.165.0" else
             "Uses the unchanged canonical codex/testdata/ephemeral-models.json.\n") +
            f"{len(original)} bytes; SHA-256 {original_hash}\n"
            "Luna reuses canonical codex/ephemeral_luna_models.json.\n"
            f"{len(derived)} bytes; SHA-256 {derived_hash}\n"
            "Only tool_mode=direct, experimental_supported_tools=[] and\n"
            "use_responses_lite=false differ from upstream Luna metadata.\n"
            "Luna bytes match Codex 0.163.0; content does not prove native version\n"
            f"or tool isolation. Prompted naming supports raw {args.version};\n"
            "the consuming runtime verifies the exact executable.\n"
        )
    print(json.dumps({"version": args.version, "full_sha256": original_hash,
                      "luna_sha256": derived_hash}, indent=2))


if __name__ == "__main__":
    main()
