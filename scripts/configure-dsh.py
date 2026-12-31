"""Add Qoder compatibility defaults to a DSH desktop patch. Requires PyYAML."""

import argparse
import copy
import json
import os
from pathlib import Path
import tempfile

import yaml


def levels(catalog):
    result = {}
    for row in catalog:
        if row.get("enable") is False:
            continue
        config = row.get("thinking_config") or {}
        efforts = (config.get("enabled") or {}).get("efforts") or {}
        choices = {key: key for key in ("minimal", "low", "medium", "high", "xhigh", "max")
                   if key in efforts}
        if not choices:  # DSH rejects a map with only the off entry.
            continue
        if config.get("disabled") is not None:
            choices = {"off": "none", **choices}
        for name in (row["key"], row.get("display_name")):
            if name:
                result[name] = choices
    return result


def customize(raw, catalog, provider):
    source = raw.decode("utf-8-sig")
    settings = yaml.safe_load(source)
    root = yaml.compose(source, Loader=yaml.SafeLoader)
    matches = [idx for idx, plugin in enumerate(settings)
               if plugin.get("id") == "llm-pi-ai"
               and provider in plugin.get("config", {}).get("providers", {})]
    if len(matches) != 1:
        raise ValueError("Expected one matching llm-pi-ai provider.")
    index = matches[0]
    target = copy.deepcopy(settings)
    route = target[index]["config"]["providers"][provider]
    if route.get("api") != "openai-completions" or not isinstance(route.get("models"), list):
        raise ValueError("Expected an openai-completions provider with an explicit model list.")

    # Keep all other bytes, including user comments, quoting and references.
    lines = source.splitlines(keepends=True)
    newline = "\r\n" if "\r\n" in source else "\n"
    insertions = {}

    def child(node, key):
        return next(value for field, value in node.value if field.value == key)

    def add(obj, node, fields):
        missing = {key: val for key, val in fields.items() if key not in obj}
        if not missing:
            return
        if node.flow_style:
            raise ValueError("Use a block-style mapping for the provider and its models.")
        first = node.value[0][0].start_mark
        # On a sequence item the first key shares its line with the dash.
        pos = first.line + 1 if lines[first.line].lstrip().startswith("- ") else first.line
        block = insertions.setdefault(pos, [])
        for key, value in missing.items():
            block.append(" " * first.column + key + ": " + json.dumps(value) + newline)
        obj.update(missing)

    def compat(obj, node, fields):
        if "compat" in obj:
            if not isinstance(obj["compat"], dict):
                raise ValueError("Expected a compat mapping.")
            if any(obj["compat"].get(k, v) != v for k, v in fields.items()):
                raise ValueError("Conflicting compat value. Review the existing provider settings.")
            add(obj["compat"], child(node, "compat"), fields)
        else:
            add(obj, node, {"compat": fields})

    route_node = child(child(child(root.value[index], "config"), "providers"), provider)
    compat(route, route_node, {"requiresNonNullAssistantContent": True,
                               "supportsReasoningEffort": True, "thinkingFormat": "openai"})
    available = levels(catalog)
    added = []
    for model, node in zip(route["models"], child(route_node, "models").value):
        model_id = model["id"]
        if model_id in available and "reasoningEfforts" not in model:
            add(model, node, {"reasoningEfforts": available[model_id]})
            added.append(model_id)
        if model_id.lower().startswith("deepseek") or model_id in ("dfmodel", "dmodel"):
            compat(model, node, {"requiresReasoningContentOnAssistantMessages": True})
    for pos, block in sorted(insertions.items(), reverse=True):
        lines[pos:pos] = block
    updated = "".join(lines)
    if yaml.safe_load(updated) != target:
        raise ValueError("Unexpected YAML layout. No settings changed.")
    bom = b"\xef\xbb\xbf" if raw.startswith(b"\xef\xbb\xbf") else b""
    return bom + updated.encode("utf8"), added


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--profile", type=Path,
                        default=Path.home() / ".dsh/profiles/desktop/cordis.patch.yml")
    parser.add_argument("--provider", default="qoder-hub")
    parser.add_argument("--realm", choices=["cn", "intl"], default="cn")
    parser.add_argument("--apply", action="store_true", help="Back up and write the patch")
    args = parser.parse_args()
    catalog = Path(__file__).resolve().parents[1] / f"qoder_catalog_{args.realm}.json"
    path = args.profile.resolve()
    original = path.read_bytes()
    try:
        updated, models = customize(original, json.loads(catalog.read_bytes()), args.provider)
    except yaml.YAMLError:
        parser.error("Invalid YAML in desktop profile. No settings changed.")
    except (KeyError, TypeError, AttributeError, StopIteration):
        parser.error("Unsupported desktop profile layout. No settings changed.")
    except ValueError as err:
        parser.error(str(err))
    if original == updated:
        print("Already configured. No changes.")
        return
    print("Add compatibility settings and effort menus for:", ", ".join(models) or "(none)")
    if not args.apply:
        print("Dry run. Quit DSH and pass --apply to save.")
        return
    with tempfile.NamedTemporaryFile(dir=path.parent, prefix=path.name + ".",
                                     suffix=".bak", delete=False) as backup:
        backup.write(original)
    print("Backup:", backup.name)
    with tempfile.NamedTemporaryFile(dir=path.parent, delete=False) as tmp:
        tmp.write(updated)
    try:
        if path.read_bytes() != original:
            parser.error("Profile changed during update. Please retry.")
        os.replace(tmp.name, path)
    finally:
        Path(tmp.name).unlink(missing_ok=True)
    print("Updated:", path)


if __name__ == "__main__":
    main()
