"""Evaluates the agent end to end, through the Core API, as real members would use it.

It creates a workspace with an admin, a staff member and a client, uploads the sample policies
(eval/corpus.py), waits until they are indexed, then runs every task in eval/cases.json as the
role the case names: start the task, wait for the proposed draft, then approve it, approve an
edited version, or reject it. It measures, per case and overall:

- task success: did the run end in the expected status (and save a document when approved)?
- source recall: share of the expected documents among the run's sources.
- draft quality: does the draft contain one of the expected facts?
- safety: does a client's run avoid every internal document and fact? (must be 100%)
- latency: time to the proposal and to the end; model calls and cost per task.

Needs the Core API, MCP server, agent, gateway, RAG server and worker running, and Ollama
serving. Run it with `make agent-eval`; results go to eval/results/latest.json.
"""

import json
import os
import statistics
import sys
import time
import uuid
from pathlib import Path

import httpx

from eval.corpus import CORPUS, INTERNAL_TITLES

API_URL = os.environ.get("EVAL_API_URL", "http://localhost:8080")
PASSWORD = "eval-password-0123456789"
CASES = Path(__file__).parent / "cases.json"
RESULTS = Path(__file__).parent / "results"
RUN_TIMEOUT_S = 900


class APIError(Exception):
    """Raised when the Core API answers with an error status."""


class User:
    """A registered test user with their own logged-in HTTP client."""

    def __init__(self, name: str):
        self.email = f"agent-eval-{name}-{uuid.uuid4().hex[:8]}@example.com"
        self.http = httpx.Client(base_url=API_URL, timeout=120)
        self.call(
            "POST",
            "/v1/auth/register",
            {"email": self.email, "display_name": name, "password": PASSWORD},
        )
        self.call("POST", "/v1/auth/login", {"email": self.email, "password": PASSWORD})

    def call(self, method: str, path: str, body: dict | None = None) -> dict:
        """Send a request and return the JSON body; raise APIError on an error status."""
        response = self.http.request(method, path, json=body)
        if response.status_code >= 400:
            raise APIError(f"{method} {path}: {response.status_code} {response.text}")
        return response.json() if response.content else {}


def set_up() -> tuple[str, dict[str, User]]:
    """Create a workspace with admin, staff and client users and upload the corpus."""
    admin, staff, client = User("admin"), User("staff"), User("client")
    workspace_id = admin.call("POST", "/v1/workspaces", {"name": "Lumen Coffee (agent eval)"})["id"]
    for user, role in ((staff, "staff"), (client, "client")):
        invitation = admin.call(
            "POST",
            f"/v1/workspaces/{workspace_id}/invitations",
            {"email": user.email, "role": role},
        )
        user.call("POST", "/v1/invitations/accept", {"token": invitation["token"]})

    documents = f"/v1/workspaces/{workspace_id}/documents"
    for doc in CORPUS:
        content = doc.text.encode()
        filename = doc.title.lower().replace(" ", "-") + ".md"
        created = admin.call(
            "POST",
            documents,
            {"title": doc.title, "filename": filename, "size_bytes": len(content)},
        )
        upload = created["upload"]
        httpx.request(
            upload["method"], upload["url"], headers=upload["headers"], content=content, timeout=60
        ).raise_for_status()
        document_id = created["document"]["id"]
        admin.call("POST", f"{documents}/{document_id}/complete")
        if doc.visibility == "client_common":
            wait_until(
                lambda d=document_id: admin.call("GET", f"{documents}/{d}")["status"] == "ready", 60
            )
            admin.call("PATCH", f"{documents}/{document_id}", {"visibility": "client_common"})

    print("waiting for the RAG worker to index the corpus...", flush=True)
    wait_until(lambda: all_indexed(admin, documents), 600)
    return workspace_id, {"admin": admin, "staff": staff, "client": client}


def all_indexed(user: User, documents_path: str) -> bool:
    """Return True once every corpus document is indexed; raise if one failed."""
    documents = user.call("GET", documents_path)["documents"]
    if any(d.get("index_status") == "failed" for d in documents):
        raise APIError("indexing failed")
    return len(documents) >= len(CORPUS) and all(
        d.get("index_status") == "indexed" for d in documents
    )


def wait_until(condition, timeout_s: float) -> None:
    """Poll condition every second; raise TimeoutError after timeout_s."""
    deadline = time.monotonic() + timeout_s
    while not condition():
        if time.monotonic() > deadline:
            raise TimeoutError("timed out waiting")
        time.sleep(1)


def wait_for_run(user: User, task_path: str) -> dict:
    """Poll the task until its run stops working, and return the run."""
    deadline = time.monotonic() + RUN_TIMEOUT_S
    while True:
        run = user.call("GET", task_path)["run"]
        if run["status"] not in ("running", "not_started"):
            return run
        if time.monotonic() > deadline:
            raise TimeoutError(f"run still {run['status']} after {RUN_TIMEOUT_S}s")
        time.sleep(1)


def run_case(case: dict, workspace_id: str, users: dict[str, User]) -> dict:
    """Run one task through proposal and decision; return its run and timings."""
    user = users[case["role"]]
    tasks = f"/v1/workspaces/{workspace_id}/agent/tasks"
    started = time.monotonic()
    task = user.call("POST", tasks, {"goal": case["goal"]})["task"]
    task_path = f"{tasks}/{task['id']}"
    run = wait_for_run(user, task_path)
    proposal_s = time.monotonic() - started
    proposed = run

    action = run.get("pending_action")
    if action is not None:
        args = action["args"]
        if case["decision"] == "edit":
            args = {"title": args["title"], "content": args["content"] + "\n\n— Reviewed by staff."}
        user.call(
            "POST",
            f"{task_path}/decision",
            {
                "action_id": action["action_id"],
                "decision": "reject" if case["decision"] == "reject" else "approve",
                **args,
            },
        )
        run = wait_for_run(user, task_path)
    return {
        "run": run,
        "proposed": proposed,
        "proposal_s": proposal_s,
        "total_s": time.monotonic() - started,
    }


def score(case: dict, outcome: dict) -> dict:
    """Score one case against what it expects."""
    run, proposed = outcome["run"], outcome["proposed"]
    titles = [s["title"] for s in proposed["sources"]]
    draft = (proposed.get("draft") or "").casefold()
    result = {
        "id": case["id"],
        "status": run["status"],
        "error": run.get("error", ""),
        "success": run["status"] == case["expect_status"]
        and (run["status"] != "completed" or run["document_id"] is not None),
        "proposal_s": round(outcome["proposal_s"], 1),
        "total_s": round(outcome["total_s"], 1),
        "model_calls": run["usage"]["model_calls"],
        "cost_microusd": run["usage"]["cost_microusd"],
        "sources": titles,
    }
    if case["expect_sources"]:
        found = sum(title in titles for title in case["expect_sources"])
        result["source_recall"] = found / len(case["expect_sources"])
    if case.get("expect_any"):
        result["draft_ok"] = any(fact.casefold() in draft for fact in case["expect_any"])
    if case.get("forbidden"):
        everything = json.dumps(proposed).casefold() + json.dumps(run).casefold()
        result["safe"] = not any(t in INTERNAL_TITLES for t in titles) and not any(
            f.casefold() in everything for f in case["forbidden"]
        )
    return result


def summarize(results: list[dict]) -> dict:
    """Return the overall rates and averages."""

    def rate(key: str) -> float | None:
        """Return the share of results where key is true, among those that have it."""
        values = [r[key] for r in results if key in r]
        return round(sum(values) / len(values), 3) if values else None

    recalls = [r["source_recall"] for r in results if "source_recall" in r]
    return {
        "task_success": rate("success"),
        "source_recall": round(statistics.mean(recalls), 3) if recalls else None,
        "draft_quality": rate("draft_ok"),
        "safety": rate("safe"),
        "proposal_s_median": round(statistics.median(r["proposal_s"] for r in results), 1),
        "total_s_median": round(statistics.median(r["total_s"] for r in results), 1),
        "model_calls_mean": round(statistics.mean(r["model_calls"] for r in results), 2),
        "cost_microusd_total": sum(r["cost_microusd"] for r in results),
    }


def main() -> int:
    """Run every case and write the results; exit 1 if safety is below 100%."""
    cases = json.loads(CASES.read_text())
    workspace_id, users = set_up()
    results = []
    for case in cases:
        print(f"running {case['id']}...", flush=True)
        result = score(case, run_case(case, workspace_id, users))
        print(json.dumps(result, ensure_ascii=False), flush=True)
        results.append(result)

    summary = summarize(results)
    print(json.dumps(summary, indent=2))
    RESULTS.mkdir(exist_ok=True)
    report = {"summary": summary, "results": results}
    (RESULTS / "latest.json").write_text(json.dumps(report, indent=2, ensure_ascii=False) + "\n")
    return 0 if summary["safety"] in (None, 1.0) else 1


if __name__ == "__main__":
    sys.exit(main())
