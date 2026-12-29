import pathlib
import subprocess
import tempfile
import unittest


class UpgradeWorkerTest(unittest.TestCase):
    def upgrade(self, initial, *, mode="auto", during="", self_restart=1, fails=False):
        script = pathlib.Path(__file__).resolve().parents[2] / "scripts/upgrade-nbco.sh"
        source = script.read_text().removesuffix('main "$@"\n')
        self.assertNotEqual(source, script.read_text())
        with tempfile.TemporaryDirectory() as directory:
            root = pathlib.Path(directory)
            binary = root / "worker"
            binary.write_text("new")
            (root / "backup").write_text("old")
            # Exercise the actual upgrade and rollback decisions with no real
            # systemd unit, network access or workspace outside this fixture.
            fixture = r"""
current_worker_bin="$1/worker"
backup_worker_bin="$1/backup"
unit_state="$2"
upgrade_worker="$3"
during="$4"
defer="$5"
defer_worker_restart_if_self() { return "$defer"; }
journalctl() { :; }
systemctl() {
    case "$1" in
        show) printf '%s\n' "$unit_state" ;;
        is-active) [[ "$unit_state" == active ]] ;;
        try-restart)
            echo "action=$1"
            case "$during" in
                stop) unit_state=inactive ;;
                fail) unit_state=failed; return 1 ;;
                stop-fail) unit_state=inactive; return 1 ;;
            esac
            ;;
        restart) echo "action=$1"; unit_state=active ;;
        *) exit 9 ;;
    esac
}
finish_worker_upgrade
"""
            result = subprocess.run(
                ["bash", "-s", "--", directory, initial, mode, during, str(self_restart)],
                input=source + fixture, text=True, capture_output=True,
            )
            self.assertEqual(result.returncode, int(fails), result.stdout + result.stderr)
            actions = [line[7:] for line in result.stdout.splitlines() if line.startswith("action=")]
            return actions, binary.read_text()

    def test_auto_does_not_activate_a_stopped_worker(self):
        for state in ("inactive", "failed", "deactivating"):
            with self.subTest(state=state):
                self.assertEqual(self.upgrade(state), ([], "new"))

    def test_active_worker_restart_or_defer(self):
        self.assertEqual(self.upgrade("active"), (["try-restart"], "new"))
        self.assertEqual(self.upgrade("active", self_restart=0), ([], "new"))
        self.assertEqual(self.upgrade("active", self_restart=2, fails=True), ([], "old"))
        self.assertEqual(self.upgrade("inactive", mode="1"), (["restart"], "new"))

    def test_operator_stop_during_restart_is_preserved(self):
        self.assertEqual(self.upgrade("active", during="stop"), (["try-restart"], "new"))
        self.assertEqual(self.upgrade("active", during="stop-fail", fails=True), (["try-restart"], "old"))

    def test_query_failure_restores_binary_without_starting_service(self):
        self.assertEqual(self.upgrade("", fails=True), ([], "old"))

    def test_failed_active_restart_recovers_previous_binary(self):
        self.assertEqual(self.upgrade("active", during="fail", fails=True), (["try-restart", "restart"], "old"))
