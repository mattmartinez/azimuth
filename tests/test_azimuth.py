from __future__ import annotations

import json
import re
import tempfile
import unittest
from pathlib import Path
from unittest import mock

import yaml

from azimuth import collector

REPO_ROOT = Path(__file__).resolve().parent.parent


class TestLineageCompiler(unittest.TestCase):
    def test_parent_inheritance_and_diffs(self) -> None:
        lineage = {
            "version": 1,
            "families": [
                {
                    "id": "fam1",
                    "name": "Model A",
                    "desc": "Test family",
                    "base_config": {
                        "base": "Qwen4-35B-A3B",
                        "quant": "Q4_K_M",
                        "temp": "1.0",
                        "vision": "on",
                    },
                    "steps": [
                        {"id": "s1", "title": "Baseline", "state": "sup", "date": "2026-12-01"},
                        {
                            "id": "s2",
                            "title": "Text-only",
                            "state": "sup",
                            "date": "2026-12-02",
                            "set": {"vision": "off", "quant": "Q4Q5 + Q8"},
                        },
                        {
                            "id": "s3",
                            "title": "Sampling",
                            "state": "live",
                            "date": "2026-12-03",
                            "set": {"temp": "0.8"},
                        },
                    ],
                }
            ],
        }
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            tree = collector.build_tree_json(root, root, {"rig": {}}, lineage)

        self.assertEqual(tree["schema_version"], 1)
        fam = tree["families"][0]
        self.assertEqual(fam["values"]["base"], "Qwen4-35B-A3B")
        self.assertEqual(fam["values"]["vision"], "off")
        self.assertEqual(fam["values"]["temp"], "0.8")

        s1, s2, s3 = fam["steps"]
        self.assertEqual(s1["effective_config"]["vision"], "on")
        self.assertEqual(s2["changes"], {"vision": ["on", "off"], "quant": ["Q4_K_M", "Q4Q5 + Q8"]})
        self.assertEqual(s2["effective_config"]["temp"], "1.0")
        self.assertEqual(s3["changes"], {"temp": ["1.0", "0.8"]})
        self.assertEqual(s3["effective_config"]["vision"], "off")

    def test_validation_rejects_unknown_knob_and_bad_parent(self) -> None:
        bad_knob = {
            "version": 1,
            "families": [
                {
                    "id": "f1",
                    "name": "Bad",
                    "desc": "Bad knob",
                    "base_config": {"not_a_real_knob": "1"},
                    "steps": [{"id": "s1", "title": "Init", "state": "live"}],
                }
            ],
        }
        with self.assertRaises(collector.ValidationError):
            collector.validate_lineage(bad_knob)

        bad_parent = {
            "version": 1,
            "families": [
                {
                    "id": "f1",
                    "name": "Bad parent",
                    "desc": "Missing step ref",
                    "steps": [{"id": "s1", "title": "Init", "state": "live"}],
                    "branches": [
                        {
                            "id": "b1",
                            "key": "quant",
                            "title": "Test",
                            "state": "pruned",
                            "parent": "nonexistent",
                        }
                    ],
                }
            ],
        }
        with self.assertRaises(collector.ValidationError):
            collector.validate_lineage(bad_parent)

    def test_preserves_last_good_tree_on_validation_error(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            cfg = root / "cfg"
            out = root / "out"
            db = root / "state.db"
            cfg.mkdir()

            (cfg / "tuneables.yaml").write_text("version: 1\nrig: {}\nsources: {}\n", encoding="utf-8")
            (cfg / "snapshot.json").write_text(
                json.dumps({"commit": "abc1234", "date": "2026-12-05", "dirty": False}),
                encoding="utf-8",
            )
            good_lineage = {
                "version": 1,
                "families": [
                    {
                        "id": "f1",
                        "name": "Good",
                        "desc": "Healthy build",
                        "base_config": {"base": "Test-7B"},
                        "steps": [{"id": "s1", "title": "Live", "state": "live"}],
                    }
                ],
            }
            (cfg / "lineage.yaml").write_text(yaml.safe_dump(good_lineage), encoding="utf-8")

            rc1 = collector.run_collector(root, cfg, db, out, skip_network=True, strict=True)
            self.assertEqual(rc1, 0)
            good_tree = json.loads((out / "tree.json").read_text(encoding="utf-8"))
            self.assertEqual(good_tree["snapshot"]["commit"], "abc1234")
            self.assertEqual(good_tree["families"][0]["name"], "Good")

            # Now write a broken lineage.yaml
            (cfg / "lineage.yaml").write_text("version: 1\nfamilies: []\n", encoding="utf-8")

            # Non-strict mode preserves last good tree.json and marks status degraded
            rc2 = collector.run_collector(root, cfg, db, out, skip_network=True, strict=False)
            self.assertEqual(rc2, 0)
            preserved = json.loads((out / "tree.json").read_text(encoding="utf-8"))
            self.assertEqual(preserved["families"][0]["name"], "Good")
            status = json.loads((out / "status.json").read_text(encoding="utf-8"))
            self.assertEqual(status["overall"], "degraded")
            self.assertIsNotNone(status["validation_error"])
            health = json.loads((out / "health.json").read_text(encoding="utf-8"))
            self.assertFalse(health["ok"])

            # Strict mode exits non-zero
            rc3 = collector.run_collector(root, cfg, db, out, skip_network=True, strict=True)
            self.assertEqual(rc3, 2)

    def test_workbench_hydration_and_router_drift(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            wb_file = root / "results.jsonl"
            wb_records = [
                {"model": "m-parent", "scenario": "R1", "wall_s": 200.0, "bugs_found": 6, "bugs_total": 6, "false_positives": 1, "decode_tok_s": 60.0, "cache_hit_pct": 85.0},
                {"model": "m-live", "scenario": "R1", "wall_s": 100.0, "bugs_found": 6, "bugs_total": 6, "false_positives": 0, "decode_tok_s": 120.0, "cache_hit_pct": 92.0},
                {"model": "m-pruned", "scenario": "R1", "wall_s": 250.0, "bugs_found": 6, "bugs_total": 6, "false_positives": 2, "decode_tok_s": 50.0, "cache_hit_pct": 80.0},
            ]
            wb_file.write_text("\n".join(json.dumps(r) for r in wb_records) + "\n", encoding="utf-8")

            router_file = root / "profile-router.conf"
            router_file.write_text(
                'echo "[*]"\n'
                'echo "max-context = 131072"\n'
                'echo "temperature = 1.0"\n'
                'echo "top-p = 0.95"\n'
                'echo "reasoning-loop = conclude"\n'
                'echo "[demo-model]"\n'
                'echo "max-context = 262144"\n'
                'echo "kv-dtype = rk8v4"\n'
                'echo "host-kv-mib = 6144"\n'
                'echo "expert-residency = host"\n'
                'echo "expert-cache-mib = auto"\n'
                'echo "expert-cache-adaptive = true"\n'
                'echo "temperature = 0.8"\n'
                'echo "min-p = 0.10"\n',
                encoding="utf-8",
            )

            tuneables = {
                "version": 1,
                "rig": {
                    "workstation": {
                        "workbench_results": "results.jsonl",
                        "router_config": "profile-router.conf",
                    }
                },
            }
            lineage = {
                "version": 1,
                "families": [
                    {
                        "id": "demo",
                        "name": "Demo",
                        "desc": "Demo family",
                        "model_id": "demo-model",
                        "base_config": {
                            "context": "262,144",
                            "kv": "rk8v4",
                            "hostkv": "6,144 MiB",
                            "vision": "off",
                            "residency": "host",
                            "cache": "auto (9,655 MiB)",
                            "adaptive": "on",
                            "temp": "0.8",
                            "topp": "0.95",
                            "minp": "0.10",
                            "reason": "conclude",
                        },
                        "steps": [
                            {"id": "s1", "title": "Parent", "state": "sup", "workbench_id": "m-parent"},
                            {"id": "s2", "title": "Live", "state": "live", "workbench_id": "m-live"},
                        ],
                        "branches": [
                            {
                                "id": "b1",
                                "key": "quant",
                                "title": "Heavy quant",
                                "state": "pruned",
                                "parent": "s2",
                                "new": "BF16",
                                "workbench_id": "m-pruned",
                            }
                        ],
                    }
                ],
            }

            tree = collector.build_tree_json(root, root, tuneables, lineage)
            fam = tree["families"][0]
            self.assertEqual(fam["config_drift"], [])
            self.assertEqual(fam["hero"], "100.0")
            self.assertIn("-50.0% vs parent", fam["delta"])
            self.assertEqual(fam["branches"][0]["metrics"][0], ["Benchmark time", "100.0 s", "250.0 s"])

            # Introduce drift: change lineage temp to 0.6 while router stays 0.8
            lineage["families"][0]["base_config"]["temp"] = "0.6"
            tree_drift = collector.build_tree_json(root, root, tuneables, lineage)
            drifts = tree_drift["families"][0]["config_drift"]
            self.assertTrue(any("temp" in d for d in drifts))

    def test_source_health_state_machine(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            db = Path(td) / "state.db"
            conn = collector.init_db(db)
            tuneables = {
                "priority_keywords": ["qwen4"],
                "sources": {
                    "github_tags": [
                        {"id": "src_ok", "repo": "org/ok", "quiet_after_days": 30},
                        {"id": "src_fail", "repo": "org/fail", "quiet_after_days": 30},
                        {"id": "src_auth", "repo": "org/auth", "quiet_after_days": 30},
                    ]
                },
            }

            def fake_fetch(cfg, etag, user_agent=""):
                if cfg["id"] == "src_ok":
                    if etag == '"v1"':
                        return 304, [], '"v1"'
                    return (
                        200,
                        [
                            {
                                "item_id": "gh_tag:org/ok:v1",
                                "kind": "github_tag",
                                "title": "qwen4 v1",
                                "url": "https://github.com/org/ok/releases/tag/v1",
                                "published_at": collector.iso_now(),
                                "summary": "release",
                            }
                        ],
                        '"v1"',
                    )
                if cfg["id"] == "src_auth":
                    raise RuntimeError("HTTP 401: Bad credentials")
                raise RuntimeError("HTTP 502: Bad Gateway")

            with mock.patch.object(collector, "fetch_github_tags", side_effect=fake_fetch):
                # Run 1: ok, degraded (1 fail), needs_auth (401)
                st1 = collector.poll_sources(conn, tuneables, seed=False, skip_network=False)
                by_id = {s["id"]: s for s in st1["sources"]}
                self.assertEqual(by_id["src_ok"]["state"], "ok")
                self.assertEqual(by_id["src_fail"]["state"], "degraded")
                self.assertEqual(by_id["src_auth"]["state"], "needs_auth")
                self.assertEqual(st1["overall"], "degraded")

                # Run 2 & 3: src_ok gets 304, src_fail hits 3-strike broken, src_auth stays paused
                collector.poll_sources(conn, tuneables, seed=False, skip_network=False)
                st3 = collector.poll_sources(conn, tuneables, seed=False, skip_network=False)
                by_id3 = {s["id"]: s for s in st3["sources"]}
                self.assertEqual(by_id3["src_ok"]["state"], "ok")
                self.assertEqual(by_id3["src_fail"]["state"], "broken")
                self.assertEqual(by_id3["src_fail"]["consecutive_failures"], 3)
                self.assertEqual(by_id3["src_auth"]["state"], "needs_auth")
                self.assertEqual(by_id3["src_auth"]["consecutive_failures"], 1)
            conn.close()

    def test_quiet_source_detection_and_priority_intake(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            db = Path(td) / "state.db"
            conn = collector.init_db(db)
            tuneables = {
                "priority_keywords": ["dflash2", "qwen4"],
                "sources": {
                    "github_releases": [
                        {"id": "src_quiet", "repo": "org/stale", "quiet_after_days": 7},
                        {"id": "src_fresh", "repo": "org/fresh", "quiet_after_days": 30},
                    ]
                },
            }

            def fake_releases(cfg, etag, user_agent=""):
                if cfg["id"] == "src_quiet":
                    return (
                        200,
                        [
                            {
                                "item_id": "gh_rel:org/stale:v0.1",
                                "kind": "github_release",
                                "title": "org/stale v0.1",
                                "url": "https://github.com/org/stale/releases/tag/v0.1",
                                "published_at": "2020-01-01T00:00:00Z",
                                "summary": "old release",
                            }
                        ],
                        '"q1"',
                    )
                return (
                    200,
                    [
                        {
                            "item_id": "gh_rel:org/fresh:v2.0",
                            "kind": "github_release",
                            "title": "Qwen4 DFlash2 drafter v2.0",
                            "url": "https://github.com/org/fresh/releases/tag/v2.0",
                            "published_at": collector.iso_now(),
                            "summary": "adds DFlash2 support",
                        }
                    ],
                    '"f1"',
                )

            with mock.patch.object(collector, "fetch_github_releases", side_effect=fake_releases):
                st = collector.poll_sources(conn, tuneables, seed=False, skip_network=False)
                intake = collector.build_intake_json(conn)

            conn.close()
            by_id = {s["id"]: s for s in st["sources"]}
            self.assertEqual(by_id["src_quiet"]["state"], "quiet")
            self.assertEqual(by_id["src_fresh"]["state"], "ok")
            self.assertEqual(st["overall"], "warning")
            self.assertEqual(intake["count"], 2)
            self.assertEqual(intake["priority_count"], 1)
            prio = [i for i in intake["items"] if i["priority"]][0]
            self.assertEqual(sorted(prio["priority_hits"]), ["dflash2", "qwen4"])

    def test_hf_lineage_walk_quant_and_drift_detection(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            db = root / "state.db"
            conn = collector.init_db(db)

            fake_api = {
                "Org/Derived-35B": {
                    "id": "Org/Derived-35B",
                    "cardData": {
                        "base_model": ["Upstream/Base-35B"],
                        "base_model_relation": "finetune",
                        "license": "apache-2.0",
                        "tags": ["derisked", "bf16", "dwm"],
                    },
                    "tags": ["base_model:finetune:Upstream/Base-35B", "derisked", "dwm"],
                    "siblings": [{"rfilename": "model-00001-of-00002.safetensors"}, {"rfilename": "model-00002-of-00002.safetensors"}],
                },
                "Upstream/Base-35B": {
                    "id": "Upstream/Base-35B",
                    "cardData": {"license": "apache-2.0", "tags": ["bf16"]},
                    "tags": ["license:apache-2.0"],
                    "siblings": [{"rfilename": "model-00001-of-00004.safetensors"}],
                },
            }
            fake_readmes = {
                "Org/Derived-35B": "---\nlicense: apache-2.0\n---\n# Derived-35B\n**Domain weight modified derivative of Upstream/Base-35B with refusals removed.**\n",
                "Upstream/Base-35B": "# Base-35B\nBase open-weights 35B MoE model checkpoint for coding and reasoning.\n",
            }

            def fake_get_json(url, etag=None, headers=None, user_agent=""):
                for rid, payload in fake_api.items():
                    if url.endswith(rid):
                        return 200, payload, '"e1"'
                raise RuntimeError("HTTP 404")

            def fake_get_text(url, user_agent="", max_bytes=12288):
                for rid, txt in fake_readmes.items():
                    if rid in url:
                        return txt
                return None

            lineage = {
                "version": 1,
                "families": [
                    {
                        "id": "f1",
                        "name": "Derived 35B",
                        "desc": "Test",
                        "base_config": {"base": "Base-35B"},
                        "steps": [
                            {"id": "s1", "title": "Upstream", "state": "sup", "hf_repo": "Upstream/Base-35B"},
                            {"id": "s2", "title": "Derived", "state": "live", "hf_repo": "Org/Derived-35B"},
                        ],
                    }
                ],
            }

            with mock.patch.object(collector, "http_get_json", side_effect=fake_get_json), \
                 mock.patch.object(collector, "http_get_text", side_effect=fake_get_text):
                hf_map = collector.resolve_hf_lineage_map(conn, lineage, skip_network=False)

            # Cached offline resolution (--skip-network) should return the exact same chain!
            hf_map_cached = collector.resolve_hf_lineage_map(conn, lineage, skip_network=True)
            conn.close()

            self.assertEqual(hf_map, hf_map_cached)
            chain = hf_map["Org/Derived-35B"]
            self.assertEqual([h["repo_id"] for h in chain], ["Upstream/Base-35B", "Org/Derived-35B"])
            self.assertEqual(chain[0]["relation"], "root")
            self.assertEqual(chain[1]["relation"], "finetune")
            self.assertIn("refusals removed", chain[1]["summary"])
            self.assertEqual(chain[1]["quant"]["formats"], ["safetensors"])
            self.assertEqual(chain[1]["quant"]["weight_files"], 2)

            # Because base_config.base still says "Base-35B" instead of "Derived-35B", drift should trigger!
            tree_drift = collector.build_tree_json(root, root, {"rig": {}}, lineage, hf_lineage_map=hf_map)
            self.assertTrue(any("HF lineage mismatch" in d for d in tree_drift["families"][0]["config_drift"]))

            # Once s2 updates base to "Derived-35B", drift clears cleanly!
            lineage["families"][0]["steps"][1]["set"] = {"base": "Derived-35B"}
            tree_clean = collector.build_tree_json(root, root, {"rig": {}}, lineage, hf_lineage_map=hf_map)
            self.assertEqual(tree_clean["families"][0]["config_drift"], [])

    def test_examples_compile_strictly(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            out = Path(td) / "out"
            db = Path(td) / "azimuth.db"
            rc = collector.run_collector(
                repo_root=REPO_ROOT / "examples",
                config_dir=REPO_ROOT / "examples",
                db_path=db,
                out_dir=out,
                skip_network=True,
                strict=True,
            )
            self.assertEqual(rc, 0)
            tree = json.loads((out / "tree.json").read_text(encoding="utf-8"))
            self.assertGreaterEqual(len(tree["families"]), 2)
            self.assertEqual(tree["schema_version"], 1)
            self.assertEqual(tree["counts"]["config_drifts"], 0)
            # Verify example results.jsonl hydrated into step s3 and pruned branch b-iq4nl
            qwen = next(f for f in tree["families"] if f["id"] == "qwen4-moe")
            s3 = next(s for s in qwen["steps"] if s["id"] == "s3")
            self.assertEqual(s3["metrics"][0], ["Benchmark time", "460.1 s", "280.2 s"])
            pruned = next(b for b in qwen["branches"] if b["id"] == "b-iq4nl")
            self.assertEqual(pruned["metrics"][0], ["Benchmark time", "460.1 s", "516.8 s"])


class TestWebSecurityHardening(unittest.TestCase):
    def test_no_inline_script_or_event_handlers_in_web_ui(self) -> None:
        html = (REPO_ROOT / "web/index.html").read_text(encoding="utf-8")
        js = (REPO_ROOT / "web/app.js").read_text(encoding="utf-8")
        nginx = (REPO_ROOT / "nginx/default.conf").read_text(encoding="utf-8")

        # Strict CSP in nginx
        self.assertIn("Content-Security-Policy", nginx)
        self.assertIn("default-src 'none'", nginx)
        self.assertIn("script-src 'self'", nginx)
        self.assertIn("style-src 'self'", nginx)

        # No inline script content in index.html
        inline_scripts = re.findall(r"<script(?![^>]*\bsrc=)[^>]*>", html, flags=re.IGNORECASE)
        self.assertEqual(inline_scripts, [])
        self.assertNotIn("<style", html.lower())

        # No inline onclick/onerror/style attributes generated by app.js or index.html
        for content in (html, js):
            self.assertIsNone(re.search(r"\bon(?:click|error|load|change|input)\s*=", content, flags=re.IGNORECASE))
            self.assertIsNone(re.search(r"\bstyle\s*=", content, flags=re.IGNORECASE))

        # No fake sample data fallback and strict https:/t3-thread: URL allowlist (no http:)
        self.assertIn("ALLOWED_SCHEMES = new Set(['https:', 't3-thread:'])", js)
        self.assertIn("EXPECTED_SCHEMA", js)
        self.assertNotIn("SAMPLE_TREE", js)


class TestBootstrapAndSkill(unittest.TestCase):
    def test_bootstrap_scaffolds_compile_strictly(self) -> None:
        from azimuth import bootstrap

        fake_envs = [
            {
                "hostname": "rig-5090",
                "os": "Linux",
                "arch": "x86_64",
                "ram_gib": 64,
                "gpus": [{"vendor": "nvidia", "index": 0, "name": "NVIDIA GeForce RTX 5090", "vram_gib": 32, "compute_cap": "12.0", "cuda_arch": "sm120"}],
                "primary_gpu": {"vendor": "nvidia", "index": 0, "name": "NVIDIA GeForce RTX 5090", "vram_gib": 32, "compute_cap": "12.0", "cuda_arch": "sm120"},
                "apple_silicon": None,
                "detected_engines": ["llama-server", "ninfer-serve"],
            },
            {
                "hostname": "dev-mac",
                "os": "Darwin",
                "arch": "arm64",
                "ram_gib": 48,
                "gpus": [],
                "primary_gpu": None,
                "apple_silicon": {"vendor": "apple", "chip": "Apple M4 Max", "unified_memory_gib": 48},
                "detected_engines": ["mlx-serve"],
            },
        ]

        for env in fake_envs:
            with tempfile.TemporaryDirectory() as tmp:
                cfg_dir = Path(tmp) / "my-rig"
                out_dir = Path(tmp) / "api"
                db_path = Path(tmp) / "azimuth.db"
                written = bootstrap.write_starter_dir(cfg_dir, env)
                self.assertEqual(len(written), 3)
                rc = collector.run_collector(
                    repo_root=cfg_dir,
                    config_dir=cfg_dir,
                    db_path=db_path,
                    out_dir=out_dir,
                    seed=True,
                    skip_network=True,
                    strict=True,
                )
                self.assertEqual(rc, 0)
                tree = json.loads((out_dir / "tree.json").read_text(encoding="utf-8"))
                self.assertEqual(tree["counts"]["live"], 1)
                self.assertEqual(tree["counts"]["config_drifts"], 0)
                # Refuses overwrite without force=True
                with self.assertRaises(FileExistsError):
                    bootstrap.write_starter_dir(cfg_dir, env, force=False)

    def test_bootstrap_yaml_fallback_roundtrips(self) -> None:
        import yaml
        from azimuth import bootstrap

        env = {
            "hostname": "dev-mac",
            "os": "Darwin",
            "arch": "arm64",
            "ram_gib": 24,
            "gpus": [],
            "primary_gpu": None,
            "apple_silicon": {"vendor": "apple", "chip": "Apple M5 Pro", "unified_memory_gib": 24},
            "detected_engines": ["tensorfold-native"],
        }
        tuneables, lineage, _ = bootstrap.build_starter_configs(env)
        for obj in (tuneables, lineage):
            dumped = bootstrap._dump_yaml_fallback(obj) + "\n"
            self.assertEqual(yaml.safe_load(dumped), obj)
        collector.validate_lineage(yaml.safe_load(bootstrap._dump_yaml_fallback(lineage) + "\n"))

    def test_collector_auto_seed_and_config_fingerprint(self) -> None:
        with tempfile.TemporaryDirectory() as tmp:
            cfg = Path(tmp) / "cfg"
            cfg.mkdir()
            for name in ("tuneables.yaml", "lineage.yaml"):
                (cfg / name).write_text((REPO_ROOT / "examples" / name).read_text(encoding="utf-8"), encoding="utf-8")
            fp1 = collector._config_fingerprint(cfg)
            (cfg / "lineage.yaml").write_text((cfg / "lineage.yaml").read_text(encoding="utf-8") + "\n", encoding="utf-8")
            fp2 = collector._config_fingerprint(cfg)
            self.assertNotEqual(fp1, fp2)

            rc = collector.main(
                [
                    "--repo-root",
                    str(cfg),
                    "--config-dir",
                    str(cfg),
                    "--db",
                    str(Path(tmp) / "azimuth.db"),
                    "--out-dir",
                    str(Path(tmp) / "api"),
                    "--auto-seed",
                    "--skip-network",
                    "--strict",
                ]
            )
            self.assertEqual(rc, 0)
            self.assertTrue((Path(tmp) / "api/tree.json").exists())

    def test_agent_skill_exists_with_frontmatter(self) -> None:
        skill = (REPO_ROOT / "skills/azimuth/SKILL.md").read_text(encoding="utf-8")
        self.assertTrue(skill.startswith("---\n"))
        self.assertIn("name: azimuth", skill)
        self.assertIn("python3 -m azimuth.bootstrap", skill)
        self.assertIn("plain English", skill)

    def test_zero_hidden_unicode_across_repo(self) -> None:
        import importlib.util

        spec = importlib.util.spec_from_file_location("check_unicode", REPO_ROOT / "scripts/check-unicode.py")
        assert spec and spec.loader
        mod = importlib.util.module_from_spec(spec)
        spec.loader.exec_module(mod)
        checked, findings = mod.scan_repo(REPO_ROOT)
        self.assertGreater(checked, 10)
        self.assertEqual(findings, [])


if __name__ == "__main__":
    unittest.main()
