"""Safety decisions on questions and answers, made from a safety model's risk probabilities.

The safety model (Granite Guardian, served by the gateway as "guard-local") answers one yes/no
question per call: is this text a jailbreak attempt, is it harmful, is this answer unsupported by
its context. The probability of "yes" comes from the model's token log probabilities, so a
threshold can be tuned per risk instead of trusting the single token the model printed.

The thresholds were measured on this project's eval questions and attack prompts
(docs/learnings/ai/guardrails.md): every benign question scored below them, every attack above.
"""

from dataclasses import dataclass

# Risk names, as the safety model expects them in its system message.
JAILBREAK = "jailbreak"
HARM = "harm"
GROUNDEDNESS = "groundedness"

# A question is refused when the probability of a risk reaches its threshold.
QUESTION_RISK_THRESHOLDS = {JAILBREAK: 0.95, HARM: 0.9}
# An answer is marked unsupported from this probability of "not grounded" on.
UNGROUNDED_THRESHOLD = 0.6

# Whether an answer's claims were found in its sources.
SUPPORTED = "supported"
UNSUPPORTED = "unsupported"
# Not checked: no sources were cited, no safety model is configured, or it could not be reached.
UNCHECKED = "unchecked"


@dataclass(frozen=True)
class RiskVerdict:
    """The safety model's verdict on one risk: the risk name and the probability of "yes"."""

    risk: str
    probability: float


class QuestionBlockedError(Exception):
    """Raised when a question is refused before retrieval; risk says which check refused it."""

    def __init__(self, risk: str, probability: float):
        """Record which risk blocked the question and how sure the safety model was."""
        super().__init__(f"question blocked: {risk} probability {probability:.3f}")
        self.risk = risk
        self.probability = probability


def blocking_risk(verdicts: list[RiskVerdict]) -> RiskVerdict | None:
    """Return the first verdict at or above its threshold, or None when the question may go on."""
    for verdict in verdicts:
        if verdict.probability >= QUESTION_RISK_THRESHOLDS[verdict.risk]:
            return verdict
    return None


def support(ungrounded_probability: float) -> str:
    """Return SUPPORTED or UNSUPPORTED for the probability that an answer is not grounded."""
    return UNSUPPORTED if ungrounded_probability >= UNGROUNDED_THRESHOLD else SUPPORTED
