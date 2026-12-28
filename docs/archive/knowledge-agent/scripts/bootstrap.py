from __future__ import annotations

import sys
from pathlib import Path

PROTOCOL_ROOT = Path(__file__).resolve().parents[2] / "agent-protocol"
sys.path.insert(0, str(PROTOCOL_ROOT / "python"))
