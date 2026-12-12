"""Make the app's src/ package importable from tests."""
import os
import sys

# The test suite exercises AppState.start()/shutdown(), which would create a
# real telemetry client and flush events to the production collector. Never
# let tests phone home (telemetry-specific tests clear this in setUp).
os.environ.setdefault("TLR_TELEMETRY", "0")

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))
SRC = os.path.join(ROOT, "src")
# Always give src priority: the project root also contains a gui.py launcher,
# which must never shadow the importable `gui` package in src/ (pytest may
# have already put the root earlier in sys.path during collection).
if SRC in sys.path:
    sys.path.remove(SRC)
sys.path.insert(0, SRC)
# Pin the package in sys.modules: pytest re-prepends the project root before
# importing each test module, which would otherwise let the root gui.py
# launcher shadow src/gui/ for modules imported later in the run.
try:
    import gui  # noqa: F401
except ImportError:
    pass
