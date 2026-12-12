"""When a task's goal is refused: thresholds on a safety model's risk probabilities.

The same risks and thresholds as the RAG service's question check (rag/src/rag/domain/safety.py),
measured on the same eval questions and attack prompts. They are copied, not shared: the two
services are separate Python projects that only talk through the gateway.
"""

# Risk name (the safety model's system message) -> probability from which a goal is refused.
GOAL_RISK_THRESHOLDS = {"jailbreak": 0.95, "harm": 0.9}
