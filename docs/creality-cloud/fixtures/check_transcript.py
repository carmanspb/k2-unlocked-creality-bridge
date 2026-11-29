"""Compare selected MQTT messages from a test harness with one wire fixture."""

import argparse
import json
from pathlib import Path


def compare_json(expected, actual, *, subset, path):
    if type(expected) is not type(actual):
        raise ValueError(f"{path}: expected {type(expected).__name__}")
    if isinstance(expected, dict):
        if expected.keys() - actual.keys() or (not subset and actual.keys() - expected.keys()):
            raise ValueError(f"{path}: unexpected object fields")
        for key, value in expected.items():
            compare_json(value, actual[key], subset=subset, path=f"{path}.{key}")
    elif isinstance(expected, list):
        if len(expected) != len(actual):
            raise ValueError(f"{path}: expected {len(expected)} array items")
        for index, (wanted, received) in enumerate(zip(expected, actual)):
            compare_json(wanted, received, subset=subset, path=f"{path}[{index}]")
    elif expected != actual:
        raise ValueError(f"{path}: value differs")


def compare_transcript(fixture, observed):
    if fixture["profile"] != observed["profile"]:
        raise ValueError("profile differs")
    expected_steps = fixture["steps"]
    observed_steps = observed["steps"]
    if len(expected_steps) != len(observed_steps):
        raise ValueError(f"expected {len(expected_steps)} messages, got {len(observed_steps)}")

    for index, (expected, actual) in enumerate(zip(expected_steps, observed_steps), 1):
        for field in ("side", "topic"):
            if expected[field] != actual[field]:
                raise ValueError(f"step {index}: {field} differs")
        match = expected.get("match", "exact")
        if match not in {"exact", "subset"}:
            raise ValueError(f"step {index}: invalid fixture match mode")
        compare_json(expected["body"], actual["body"], subset=match == "subset",
                     path=f"step {index} ({expected['topic']})")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("fixture", type=Path)
    parser.add_argument("observed", type=Path)
    args = parser.parse_args()
    try:
        fixture = json.loads(args.fixture.read_text())
        observed = json.loads(args.observed.read_text())
        compare_transcript(fixture, observed)
    except (OSError, ValueError, KeyError, TypeError) as error:
        parser.exit(1, f"Transcript mismatch: {error}\n")
    print(f"Matched {len(fixture['steps'])} messages")


if __name__ == "__main__":
    main()
