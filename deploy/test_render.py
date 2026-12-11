"""Rejection paths of render.py: python3 -m unittest discover -s deploy"""

import contextlib
import io
import json
import shutil
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import render

SRC = Path(__file__).resolve().parent


class RenderTest(unittest.TestCase):
    def setUp(self):
        self.dir = Path(tempfile.mkdtemp())
        for f in ("gateway.env", "config.tmpl.json", "grants.example.json"):
            shutil.copy(SRC / f, self.dir / f)
        self.addCleanup(shutil.rmtree, self.dir)
        patcher = mock.patch.object(render, "HERE", self.dir)
        patcher.start()
        self.addCleanup(patcher.stop)
        # These tests render the static grants file by default; the dynamic
        # tests switch the property key back on.
        self.set_env("GRANTS_PROPERTY_KEY=fullsend.grants", "GRANTS_PROPERTY_KEY=")
        self.set_env("CLOUD_ID=00000000-0000-0000-0000-000000000000", "CLOUD_ID=")
        self.grants = self.dir / "grants.example.json"

    def write_grants(self, value):
        self.grants.write_text(value if isinstance(value, str) else json.dumps(value))

    def good(self):
        return json.loads((SRC / "grants.example.json").read_text())

    def set_env(self, old, new):
        p = self.dir / "gateway.env"
        text = p.read_text()
        self.assertIn(old, text)
        p.write_text(text.replace(old, new))

    def enable_dynamic(self, **overrides):
        """Rewrite the dynamic-grants keys fresh, with overrides."""
        env = {
            "CLOUD_ID": "11111111-2222-3333-4444-555555555555",
            "GRANTS_PROPERTY_KEY": "fullsend.gateway.grant",
            "GRANTS_REFRESH_SECONDS": "300",
        }
        env.update(overrides)
        p = self.dir / "gateway.env"
        out = []
        for line in p.read_text().splitlines():
            key = line.partition("=")[0]
            if key in env:
                out.append(f"{key}={env.pop(key)}")
            else:
                out.append(line)
        for key, value in env.items():  # keys not yet present in the file
            out.append(f"{key}={value}")
        p.write_text("\n".join(out) + "\n")

    def test_example_renders(self):
        cfg = json.loads(render.render(self.grants))
        self.assertEqual(cfg["audience"], "fullsend-jira-gateway")
        self.assertEqual(len(cfg["grants"]), 4)
        self.assertTrue(cfg["read_client_secret_file"].startswith("/etc/jira-gateway/"))
        self.assertNotIn("grants_property_key", cfg)
        self.assertNotIn("debug", cfg)

    def test_debug_key_refused(self):
        # There is no DEBUG setting: the key is unknown, wherever it is set.
        p = self.dir / "gateway.env"
        self.assertNotIn("DEBUG", p.read_text())
        p.write_text(p.read_text() + "DEBUG=false\n")
        with self.assertRaises(ValueError):
            render.load_env()

    def test_rejections(self):
        g = self.good()
        cases = {
            "numeric id": [dict(g[0], repository_id=1)],
            "leading-zero id": [dict(g[0], repository_id="0" + g[0]["repository_id"])],
            "zero owner id": [dict(g[0], repository_owner_id="0")],
            "extra key": [dict(g[0], ref="main")],
            "bad level": [dict(g[0], level="admin")],
            "lowercase project": [dict(g[0], projects=["abc"])],
            "empty projects": [dict(g[0], projects=[])],
            "bad repo": [dict(g[0], repository='x"] || true')],
            "ids differ between entries": [g[2], dict(g[3], repository_id="999999999")],
            "level conflict": [g[0], dict(g[0], level="write")],
            "id shared by two repos": [g[0], dict(g[2], repository_id="100000001")],
            "empty": [],
        }
        for name, grants in cases.items():
            with self.subTest(name):
                self.write_grants(grants)
                with self.assertRaises(ValueError):
                    render.render(self.grants)

    def test_duplicate_json_key(self):
        self.write_grants('[{"repository":"a/b","repository":"c/d"}]')
        with self.assertRaises(ValueError):
            render.render(self.grants)

    def test_entries_merged_and_normalised(self):
        # An exact duplicate is idempotent, and the mixed repository renders
        # as one entry per level.
        cfg = json.loads(render.render(self.grants))
        mixed = [
            g for g in cfg["grants"] if g["repository"] == "example-org/example-mixed"
        ]
        self.assertEqual(
            [(g["level"], g["projects"]) for g in mixed],
            [("read", ["ABC"]), ("write", ["DEF"])],
        )
        self.write_grants(json.dumps(self.good() + [self.good()[2]]))
        cfg2 = json.loads(render.render(self.grants))
        self.assertEqual(cfg, cfg2)

    def test_dynamic_render(self):
        self.enable_dynamic()
        cfg = json.loads(render.render(self.grants))
        self.assertEqual(cfg["grants_property_key"], "fullsend.gateway.grant")
        self.assertEqual(cfg["cloud_id"], "11111111-2222-3333-4444-555555555555")
        self.assertEqual(cfg["grants_refresh_seconds"], 300)
        self.assertEqual(cfg["grants"], [])

    def test_dynamic_env_rejections(self):
        for name, overrides in (
            ("no cloud id", {"CLOUD_ID": ""}),
            ("bad property key", {"GRANTS_PROPERTY_KEY": "not a key"}),
            ("cloud id without property key", {"GRANTS_PROPERTY_KEY": ""}),
            ("refresh too small", {"GRANTS_REFRESH_SECONDS": "30"}),
            ("refresh too big", {"GRANTS_REFRESH_SECONDS": "3601"}),
            ("refresh zero", {"GRANTS_REFRESH_SECONDS": "0"}),
        ):
            with self.subTest(name):
                self.enable_dynamic(**overrides)
                with self.assertRaises(ValueError):
                    render.load_env()

    def test_local_env_sets_the_cloud_id(self):
        self.enable_dynamic()
        (self.dir / "gateway.local.env").write_text(
            "CLOUD_ID=99999999-8888-7777-6666-555555555555\n"
        )
        self.assertEqual(
            render.load_env()["CLOUD_ID"], "99999999-8888-7777-6666-555555555555"
        )

    def test_env_shell_value(self):
        env = (self.dir / "gateway.env").read_text().replace("R=us-central1", "R=$(id)")
        (self.dir / "gateway.env").write_text(env)
        with self.assertRaises(ValueError):
            render.load_env()

    def test_env_project_any_environment(self):
        # There is no rule on the environment a project id names: only its format.
        for good in ("my-team-prod-gw", "example-prod-project", "dev-and-prod"):
            with self.subTest(project=good):
                (self.dir / "gateway.local.env").write_text(f"P={good}\n")
                self.assertEqual(render.load_env()["P"], good)

    def test_env_project_format(self):
        for bad in (
            "Example-project",
            "abcde",  # too short
            "1-example-project",
            "example-project-",
            "example_project",
            "a" * 31,
        ):
            with self.subTest(project=bad):
                (self.dir / "gateway.local.env").write_text(f"P={bad}\n")
                with self.assertRaises(ValueError) as cm:
                    render.load_env()
                self.assertIn("P must be a GCP project id", str(cm.exception))

    def test_service_name_rule(self):
        for good in ("fullsend-jira-gateway", "jira-gw-prod", "a" * 30):
            with self.subTest(name=good):
                (self.dir / "gateway.local.env").write_text(f"N={good}\n")
                self.assertEqual(render.load_env()["N"], good)
        for bad in (
            "Jira-gw",  # upper case
            "1jira-gw",  # leading digit
            "jira-gw-",  # trailing hyphen
            "jira",  # shorter than a service account id allows
            "a" * 31,  # longer than a service account id allows
            "jira_gw",
            "jira:gw/x",  # passes the shell-value check, not the name rule
        ):
            with self.subTest(name=bad):
                (self.dir / "gateway.local.env").write_text(f"N={bad}\n")
                with self.assertRaises(ValueError) as cm:
                    render.load_env()
                self.assertIn("N must be", str(cm.exception))
        (self.dir / "gateway.local.env").write_text("N=jira-gw;id\n")
        with self.assertRaises(ValueError):
            render.load_env()

    def test_audience_defaults_to_the_service_name(self):
        self.assertIn("\nAUD=\n", (self.dir / "gateway.env").read_text())
        self.assertEqual(render.load_env()["AUD"], "fullsend-jira-gateway")
        (self.dir / "gateway.local.env").write_text("N=jira-gw-prod\n")
        self.assertEqual(render.load_env()["AUD"], "jira-gw-prod")
        cfg = json.loads(render.render(self.grants))
        self.assertEqual(cfg["audience"], "jira-gw-prod")

    def test_explicit_audience_kept(self):
        self.set_env("\nAUD=\n", "\nAUD=jira-gateway.example.com\n")
        (self.dir / "gateway.local.env").write_text("N=jira-gw-prod\n")
        self.assertEqual(render.load_env()["AUD"], "jira-gateway.example.com")

    def test_secret_names_derived_from_the_service_name(self):
        (self.dir / "gateway.local.env").write_text("N=jira-gw-prod\n")
        env = render.load_env()
        self.assertEqual(
            [env[k] for k in render.SECRET_SUFFIXES],
            [
                "jira-gw-prod-grants",
                "jira-gw-prod-read-client-id",
                "jira-gw-prod-read-client-secret",
                "jira-gw-prod-write-client-id",
                "jira-gw-prod-write-client-secret",
            ],
        )

    def test_explicit_secret_names_kept(self):
        self.set_env("\nREAD_ID_SECRET=\n", "\nREAD_ID_SECRET=shared-read-id\n")
        env = render.load_env()
        self.assertEqual(env["READ_ID_SECRET"], "shared-read-id")
        self.assertEqual(env["CONFIG_SECRET"], "fullsend-jira-gateway-grants")
        self.set_env("\nREAD_ID_SECRET=shared-read-id\n", "\nREAD_ID_SECRET=a/b\n")
        with self.assertRaises(ValueError):
            render.load_env()

    def test_other_local_file(self):
        prod = self.dir / "prod.local.env"
        prod.write_text("P=my-team-prod-gw\nN=jira-gw-prod\nMIN_INSTANCES=1\n")
        (self.dir / "gateway.local.env").write_text("P=my-team-gateway\n")
        out, err = self.run_main("--print-env", "--local", str(prod))
        self.assertIn("P=my-team-prod-gw", out.splitlines())
        self.assertIn("N=jira-gw-prod", out.splitlines())
        self.assertIn("MIN_INSTANCES=1", out.splitlines())
        for key in ("MIN_INSTANCES", "N", "P"):
            self.assertIn(f"prod.local.env overrides {key}", err)
        self.assertNotIn("gateway.local.env", err)
        self.assertNotIn("my-team-prod-gw", err)

    def test_named_local_file_must_exist(self):
        with self.assertRaises(ValueError) as cm:
            render.load_env(local=self.dir / "missing.local.env")
        self.assertIn("missing.local.env", str(cm.exception))

    def test_project_flag_overrides_both_files(self):
        self.set_env("P=example-project", "P=env-file-project")
        (self.dir / "gateway.local.env").write_text("P=local-file-project\n")
        out, err = self.run_main("--print-env", "--project", "flag-project")
        self.assertIn("P=flag-project", out.splitlines())
        self.assertIn("command line overrides P", err)
        self.assertNotIn("flag-project", err)

    def test_project_flag_checked(self):
        with self.assertRaises(ValueError) as cm:
            render.load_env(project="Bad_Project")
        self.assertIn("P must be a GCP project id", str(cm.exception))

    def test_project_flag_passes_the_placeholder_check(self):
        # gateway.env still has the placeholder; --project replaces it.
        env = render.load_env(execute=True, project="my-team-prod-gw")
        self.assertEqual(env["P"], "my-team-prod-gw")
        # The placeholder CLOUD_ID is still refused with dynamic grants.
        self.enable_dynamic(CLOUD_ID="00000000-0000-0000-0000-000000000000")
        with self.assertRaises(ValueError) as cm:
            render.load_env(execute=True, project="my-team-prod-gw")
        self.assertIn("CLOUD_ID", str(cm.exception))

    def test_local_env_sets_the_project(self):
        (self.dir / "gateway.local.env").write_text("# mine\nP=my-team-gateway\n")
        self.assertEqual(render.load_env()["P"], "my-team-gateway")

    def test_local_env_overrides_the_allowlisted_keys(self):
        self.enable_dynamic()
        (self.dir / "gateway.local.env").write_text(
            "# mine\nP=my-team-gateway\nCLOUD_ID=99999999-8888-7777-6666-555555555555\n"
            "GRANTS_PROPERTY_KEY=example.grant\nGRANTS_REFRESH_SECONDS=600\n"
        )
        env = render.load_env()
        self.assertEqual(env["P"], "my-team-gateway")
        self.assertEqual(env["CLOUD_ID"], "99999999-8888-7777-6666-555555555555")
        self.assertEqual(env["GRANTS_PROPERTY_KEY"], "example.grant")
        self.assertEqual(env["GRANTS_REFRESH_SECONDS"], "600")

    def test_local_env_accepts_the_eight_keys(self):
        self.enable_dynamic()
        (self.dir / "gateway.local.env").write_text(
            "P=my-team-prod-gw\nR=europe-west1\nN=jira-gw-prod\n"
            "CLOUD_ID=99999999-8888-7777-6666-555555555555\n"
            "GRANTS_PROPERTY_KEY=example-grant\nGRANTS_REFRESH_SECONDS=600\n"
            "MIN_INSTANCES=1\nMAX_INSTANCES=2\n"
        )
        out, err = self.run_main("--print-env")
        self.assertEqual(
            sorted(render.LOCAL_KEYS),
            sorted(line.split(" overrides ")[1] for line in err.splitlines()),
        )
        for kv in ("R=europe-west1", "MIN_INSTANCES=1", "MAX_INSTANCES=2"):
            self.assertIn(kv, out.splitlines())

    def test_local_env_rejects_other_keys(self):
        # Only the eight LOCAL_KEYS may be overridden locally; any other setting,
        # known or not, is an error naming it. AUD and the secret names are trust
        # configuration and stay in the reviewed gateway.env.
        for key, value in (
            ("ISSUER", "https://issuer.example"),
            ("AUD", "other"),
            ("CONFIG_SECRET", "other-grants"),
            ("READ_ID_SECRET", "other"),
            ("READ_SECRET_SECRET", "other"),
            ("WRITE_ID_SECRET", "other"),
            ("WRITE_SECRET_SECRET", "other"),
            ("CONCURRENCY", "5"),
            ("CPU", "2"),
            ("MEMORY", "1Gi"),
            ("MAX_RESPONSE_BYTES", "1048576"),
            ("FILTER_SLOTS", "1"),
            ("X", "foo"),
        ):
            with self.subTest(key=key):
                (self.dir / "gateway.local.env").write_text(
                    f"P=my-team-gateway\n{key}={value}\n"
                )
                with self.assertRaises(ValueError) as cm:
                    render.load_env()
                self.assertIn(key, str(cm.exception))

    def test_local_env_rejects_duplicate_keys(self):
        (self.dir / "gateway.local.env").write_text("P=a-project\nP=b-project\n")
        with self.assertRaises(ValueError):
            render.load_env()

    def run_main(self, *argv):
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            render.main(list(argv))
        return out.getvalue(), err.getvalue()

    def test_overrides_named_on_stderr_only(self):
        self.enable_dynamic()
        (self.dir / "gateway.local.env").write_text(
            "P=my-team-gateway\nCLOUD_ID=99999999-8888-7777-6666-555555555555\n"
        )
        out, err = self.run_main("--print-env")
        # stdout is what deploy.sh evals: only KEY=VALUE lines.
        for line in out.splitlines():
            self.assertRegex(line, r"^[A-Z_]+=[A-Za-z0-9._:/-]*$")
        self.assertIn("P=my-team-gateway", out.splitlines())
        self.assertIn("gateway.local.env overrides P", err)
        self.assertIn("gateway.local.env overrides CLOUD_ID", err)
        self.assertNotIn("my-team-gateway", err)
        self.assertNotIn("99999999", err)
        out, err = self.run_main("--print-gomemlimit")
        self.assertEqual(out, "409MiB\n")
        self.assertIn("overrides P", err)

    def test_placeholder_project_refused_for_execute(self):
        # A dry run may use the placeholder project; a real deploy may not.
        self.assertEqual(render.load_env()["P"], "example-project")
        with self.assertRaises(ValueError) as cm:
            render.load_env(execute=True)
        self.assertIn("placeholder", str(cm.exception))
        with self.assertRaises(SystemExit):
            self.run_main("--print-env", "--execute")
        (self.dir / "gateway.local.env").write_text("P=my-team-gateway\n")
        self.assertEqual(render.load_env(execute=True)["P"], "my-team-gateway")

    def test_placeholder_cloud_id_refused_for_execute(self):
        # With dynamic grants on, a dry run may use gateway.env's all-zero
        # CLOUD_ID; a real deploy may not.
        placeholder = "00000000-0000-0000-0000-000000000000"
        self.enable_dynamic(CLOUD_ID=placeholder)
        local = self.dir / "gateway.local.env"
        local.write_text("P=my-team-gateway\n")
        self.assertEqual(render.load_env()["CLOUD_ID"], placeholder)
        with self.assertRaises(ValueError) as cm:
            render.load_env(execute=True)
        self.assertIn("placeholder", str(cm.exception))
        self.assertIn("CLOUD_ID", str(cm.exception))
        with self.assertRaises(SystemExit):
            self.run_main("--print-env", "--execute")
        local.write_text(
            "P=my-team-gateway\nCLOUD_ID=11111111-2222-3333-4444-555555555555\n"
        )
        self.assertEqual(
            render.load_env(execute=True)["CLOUD_ID"],
            "11111111-2222-3333-4444-555555555555",
        )
        # Static grants: CLOUD_ID is empty, so there is nothing to refuse.
        local.write_text("P=my-team-gateway\nCLOUD_ID=\nGRANTS_PROPERTY_KEY=\n")
        self.assertEqual(render.load_env(execute=True)["CLOUD_ID"], "")

    def test_memory_budget(self):
        self.set_env("CONCURRENCY=10", "CONCURRENCY=80")
        with self.assertRaises(ValueError) as cm:
            render.load_env()
        self.assertIn("exceeds GOMEMLIMIT", str(cm.exception))

    def test_min_instances_bound(self):
        self.set_env("MIN_INSTANCES=0", "MIN_INSTANCES=2")
        with self.assertRaises(ValueError):
            render.load_env()

    def test_rendered_response_cap(self):
        cfg = json.loads(render.render(self.grants))
        self.assertEqual(cfg["max_response_bytes"], 3145728)
        self.assertEqual(cfg["filter_slots"], 2)

    def test_gomemlimit(self):
        self.assertEqual(render.gomemlimit_bytes(render.load_env()) >> 20, 409)

    def test_old_defaults_no_longer_fit(self):
        self.set_env("MAX_RESPONSE_BYTES=3145728", "MAX_RESPONSE_BYTES=8388608")
        with self.assertRaises(ValueError) as cm:
            render.load_env()
        self.assertIn("exceeds GOMEMLIMIT", str(cm.exception))

    def test_env_name_no_prefix(self):
        # N needs no fixed prefix; the name rule is in test_service_name_rule.
        self.set_env("N=fullsend-jira-gateway\n", "N=fullsend-inference-gateway\n")
        self.assertEqual(render.load_env()["N"], "fullsend-inference-gateway")
        self.set_env("N=fullsend-inference-gateway\n", "N=Fullsend-gateway\n")
        with self.assertRaises(ValueError):
            render.load_env()


if __name__ == "__main__":
    unittest.main()
