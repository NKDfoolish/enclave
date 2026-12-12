import httpx
from langgraph.checkpoint.memory import InMemorySaver

from agent.app.graph import build_graph
from agent.app.runs import Runs
from agent.domain.run import Limits
from agent.transport.http import create_app
from tests.test_runs import TASK, WORKSPACE, FakeLibrary, FakeModel

SERVICE_TOKEN = "service-token-for-tests"


def new_client():
    library = FakeLibrary()
    runs = Runs(build_graph(FakeModel(), Limits(), InMemorySaver()), library.tools_for, Limits())
    app = create_app(runs, SERVICE_TOKEN)
    transport = httpx.ASGITransport(app=app)
    headers = {"Authorization": f"Bearer {SERVICE_TOKEN}"}
    return httpx.AsyncClient(transport=transport, base_url="http://agent", headers=headers), runs


START = {"task_id": TASK, "workspace_id": WORKSPACE, "goal": "Compare", "mcp_token": "enc_mcp_x"}


async def test_routes_need_the_service_token():
    client, _ = new_client()
    async with client:
        response = await client.get(f"/runs/{TASK}", headers={"Authorization": "Bearer wrong"})
        assert response.status_code == 401
        assert (await client.get("/healthz", headers={"Authorization": ""})).status_code == 200


async def test_start_view_and_conflicts():
    client, runs = new_client()
    async with client:
        assert (await client.get(f"/runs/{TASK}")).status_code == 404
        assert (await client.post("/runs", json=START)).status_code == 202
        assert (await client.post("/runs", json=START)).status_code == 409
        await runs.wait(TASK)
        run = (await client.get(f"/runs/{TASK}")).json()
        assert run["status"] == "waiting_approval"
        assert run["usage"]["max_model_calls"] == Limits().max_model_calls
        resume = await client.post(f"/runs/{TASK}/resume", json={"mcp_token": "enc_mcp_y"})
        assert resume.status_code == 409  # waits for a decision, not interrupted
        assert (await client.post(f"/runs/{TASK}/cancel")).status_code == 202
        assert (await client.get(f"/runs/{TASK}")).json()["status"] == "cancelled"


async def test_invalid_bodies_are_rejected():
    client, _ = new_client()
    async with client:
        response = await client.post("/runs", json=START | {"goal": ""})
        assert response.status_code == 422
        response = await client.post("/runs", json=START | {"task_id": "not-a-uuid"})
        assert response.status_code == 422
