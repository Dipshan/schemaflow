import os
import time
import random
import threading
import subprocess
import statistics
from collections import Counter
from concurrent.futures import ThreadPoolExecutor

import psycopg

URL = os.environ.get(
    "PGROLL_URL",
    "postgres://postgres:postgres@localhost:5432/pgroll_benchmark?sslmode=disable"
)

WORKERS = 10
DURATION = 15
TABLE = "title_bench_50k"
EXPECTED_ROWS = 50000

MIGRATION = os.path.expanduser(
    "~/schemaflow-pgroll-match/migrations/002_rename_50k_movie_title.yaml"
)

latencies = []
errors = Counter()
successful = 0
reads = 0
writes = 0
acknowledged = {}
lock = threading.Lock()
start_event = threading.Event()
migration_result = {}

def worker(worker_id):
    global successful, reads, writes

    rng = random.Random(worker_id)
    connection = psycopg.connect(URL, autocommit=True)
    connection.execute("SET search_path TO benchmark_match, public")
    connection.execute("SET statement_timeout = '2000ms'")

    start_event.wait()
    end = time.monotonic() + DURATION
    sequence = 0

    try:
        while time.monotonic() < end:
            row_id = worker_id + 1
            is_update = sequence % 2 == 1
            sequence += 1

            value = f"PGROLL_LIVE_{worker_id}_{sequence}"
            started = time.perf_counter()

            try:
                if is_update:
                    connection.execute(
                        f"UPDATE {TABLE} SET primary_title = %s WHERE id = %s",
                        (value, row_id)
                    )
                else:
                    connection.execute(
                        f"SELECT primary_title FROM {TABLE} WHERE id = %s",
                        (row_id,)
                    ).fetchone()

                elapsed = (time.perf_counter() - started) * 1000

                with lock:
                    latencies.append(elapsed)
                    successful += 1

                    if is_update:
                        writes += 1
                        acknowledged[row_id] = value
                    else:
                        reads += 1

            except Exception as exc:
                with lock:
                    errors[type(exc).__name__] += 1

    finally:
        connection.close()

def migrate():
    start_event.wait()
    time.sleep(2)

    command = [
        "pgroll", "start", MIGRATION,
        "--postgres-url", URL,
        "--schema", "benchmark_match",
        "--pgroll-schema", "pgroll_match_meta"
    ]

    started = time.perf_counter()
    result = subprocess.run(
        command,
        capture_output=True,
        text=True
    )

    migration_result["duration"] = time.perf_counter() - started
    migration_result["returncode"] = result.returncode
    migration_result["stdout"] = result.stdout
    migration_result["stderr"] = result.stderr

print("Starting 10-worker pgroll live-migration experiment")

migration_thread = threading.Thread(target=migrate)
migration_thread.start()

with ThreadPoolExecutor(max_workers=WORKERS) as pool:
    futures = [pool.submit(worker, i) for i in range(WORKERS)]
    start_event.set()

    for future in futures:
        future.result()

migration_thread.join()

print("\nPerformance results")
print("Successful operations:", successful)
print("Successful SELECTs:", reads)
print("Successful UPDATEs:", writes)
print("Throughput (ops/sec):", round(successful / DURATION, 2))

if latencies:
    sorted_latencies = sorted(latencies)

    def percentile(p):
        index = min(
            len(sorted_latencies) - 1,
            int((len(sorted_latencies) - 1) * p)
        )
        return sorted_latencies[index]

    print("P95 latency (ms):", round(percentile(0.95), 3))
    print("P99 latency (ms):", round(percentile(0.99), 3))

print("Operation errors:", dict(errors))

print("\nMigration results")
print("Exit code:", migration_result.get("returncode"))
print("Duration (seconds):", round(migration_result.get("duration", 0), 3))
print(migration_result.get("stdout", ""))
print(migration_result.get("stderr", ""))

print("\nIntegrity verification")

with psycopg.connect(URL) as connection:
    with connection.cursor() as cursor:
        cursor.execute(
            f"SELECT COUNT(*) FROM benchmark_match.{TABLE}"
        )
        row_count = cursor.fetchone()[0]

        print("Row count:", row_count)
        print("Expected rows:", EXPECTED_ROWS)

        columns = []
        cursor.execute(
            """
            SELECT column_name
            FROM information_schema.columns
            WHERE table_schema = 'benchmark_match'
              AND table_name = %s
            """,
            (TABLE,)
        )

        columns = [row[0] for row in cursor.fetchall()]
        column = "movie_title" if "movie_title" in columns else "primary_title"

        mismatches = []

        for row_id, expected in acknowledged.items():
            cursor.execute(
                f"SELECT {column} FROM benchmark_match.{TABLE} WHERE id = %s",
                (row_id,)
            )
            result = cursor.fetchone()

            if not result or result[0] != expected:
                mismatches.append(row_id)

        print("Acknowledged rows checked:", len(acknowledged))
        print("Mismatches:", mismatches)
        print(
            "Integrity:",
            "PASS" if row_count == EXPECTED_ROWS and not mismatches else "FAIL"
        )
