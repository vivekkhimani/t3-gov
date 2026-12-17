#!/usr/bin/env python3
"""Compare two disposable Postgres instances with two databases on one host."""
import argparse
import json
import os
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
from pathlib import Path
import subprocess
import tempfile
import time

GOV = Path(__file__).resolve().parents[1] / "bin" / "gov"


def run(*args, cwd=None, env=None):
    return subprocess.run(args, check=True, text=True, stdout=subprocess.PIPE,
                          cwd=cwd, env=env, timeout=90).stdout.strip()


def parallel(fn, items):
    with ThreadPoolExecutor(max_workers=2) as pool:
        return list(pool.map(fn, items))


def sql(server, database, statement):
    return run("docker", "exec", server, "psql", "-U", "postgres", "-d", database,
               "-v", "ON_ERROR_STOP=1", "-tAc", statement)


def trial(image, shared, pair):
    with tempfile.TemporaryDirectory() as tmp, ExitStack() as cleanup:
        root = Path(tmp).resolve()
        source = root / "repo"
        run("git", "init", "-q", source)
        run("git", "-c", "user.name=trial", "-c", "user.email=trial@example.invalid",
            "commit", "-qm", "base", "--allow-empty", cwd=source)
        trees = [root / "feature-a", root / "feature_a"]
        for tree in trees:
            run("git", "worktree", "add", "-q", "--detach", tree, cwd=source)

        # Keep the user's Docker context while isolating all gov state and settings.
        env = dict(os.environ, HOME=tmp, XDG_CONFIG_HOME=tmp, XDG_STATE_HOME=tmp,
                   DOCKER_CONFIG=os.environ.get("DOCKER_CONFIG", str(Path.home() / ".docker")))

        def gov(tree, *args):
            return run(GOV, "wt", *args, cwd=tree, env=env)

        def start(server):
            run("docker", "start", server)
            for _ in range(200):
                if subprocess.run(["docker", "exec", server, "pg_isready", "-q", "-h",
                                   "127.0.0.1", "-U", "postgres"], timeout=10).returncode == 0:
                    return
                time.sleep(0.1)
            raise RuntimeError("Postgres readiness timeout")

        def prepare(i):
            tree = trees[i]
            server = servers[0 if shared else i]
            if shared:
                (tree / "gov.toml").write_text(
                    f'version=1\n[plugins.pg-template]\ncontainer="{server}"\n')
                gov(tree, "up")
                db = json.loads(gov(tree, "env", "--json"))["PGDATABASE"]
            else:
                db = "trial"
                sql(server, "postgres", "CREATE DATABASE trial")
            sql(server, db, f"CREATE TABLE proof(id int); INSERT INTO proof VALUES ({i})")
            return server, db

        servers = []
        begin = time.monotonic()
        for _ in range(1 if shared else 2):
            server = run("docker", "create", "--pull=never", "--network=none",
                         "-e", "POSTGRES_HOST_AUTH_METHOD=trust", image)
            cleanup.callback(run, "docker", "rm", "-fv", server)
            servers.append(server)
        parallel(start, servers)
        dbs = parallel(prepare, range(2))
        for i, (server, db) in enumerate(dbs):
            if sql(server, db, "SELECT id FROM proof") != str(i):
                raise RuntimeError("isolation check failed")
        elapsed = time.monotonic() - begin
        # One comparable reading after readiness. This is not peak or host memory.
        sizes = run("docker", "stats", "--no-stream", "--format", "{{.MemUsage}}",
                    *servers).splitlines()
        if len(sizes) != len(servers):
            raise RuntimeError("missing Docker stats")
        units = {"KiB": 1/1024, "MiB": 1, "GiB": 1024}
        memory = 0
        for row in sizes:
            value = row.split("/")[0].strip()
            memory += float(value[:-3]) * units[value[-3:]]
        if shared:
            for tree in trees:
                gov(tree, "down", "--destroy")
            if json.loads(gov(trees[0], "list", "--json")):
                raise RuntimeError("leftover allocations")
    return dict(pair=pair, mode="shared" if shared else "separate", servers=len(servers),
                ready_seconds=round(elapsed, 3), ready_container_mib=round(memory, 2),
                isolated_databases=2, image=image)


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--pairs", type=int, default=1)
    parser.add_argument("--image", default="postgres:17-alpine")
    options = parser.parse_args()
    if options.pairs < 1 or not GOV.is_file():
        parser.error("build bin/gov with make build and specify at least one pair")
    digest = run("docker", "image", "inspect", "--format", "{{.Id}}", options.image)
    for index in range(options.pairs):
        for mode in (bool(index % 2), not bool(index % 2)):
            print(json.dumps(trial(digest, mode, index + 1)), flush=True)
