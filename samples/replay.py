"""Replay a synthetic FareWeave scenario against a running ledger.

Usage:
    python3 samples/replay.py [BASE_URL] [SCENARIO_JSON]

Defaults to http://127.0.0.1:8080 and samples/month-end.json (relative to
this script). The scenario modifies and closes cycles in the ledger; use a
fresh ledger path for each repetition.
"""

import json
import sys
from pathlib import Path
from urllib.request import Request, urlopen


def main():
    base = sys.argv[1].rstrip("/") if len(sys.argv) > 1 else "http://127.0.0.1:8080"
    scenario = Path(sys.argv[2]) if len(sys.argv) > 2 else Path(__file__).with_name("month-end.json")
    steps = json.loads(scenario.read_text(encoding="utf-8"))
    for step in steps:
        path = step["path"]
        body = json.dumps(step["body"]).encode("utf-8") if "body" in step else None
        request = Request(
            base + path, data=body, method=step["method"],
            headers={"Content-Type": "application/json"},
        )
        with urlopen(request, timeout=5) as response:
            payload = response.read()
            print(step["method"], path, response.status)
            if payload:
                print(json.dumps(json.loads(payload), indent=2))


if __name__ == "__main__":
    main()
