"""The fixed prompts and passages every run uses, so results are comparable across servers."""

# A policy excerpt shaped like what the RAG service sends: sources first, then the question.
_CONTEXT = """<source number="1" title="Refund policy" section="Returns">
Customers may return unopened coffee beans within 14 days of delivery for a full refund.
Opened bags can be exchanged for another blend within 7 days if the customer is unhappy with
the taste. Refunds go back to the original payment method within 5 business days.
</source>
<source number="2" title="Wholesale terms" section="Payment">
Wholesale clients pay within 30 days of the invoice date. Orders above 50 kg get a 12% discount.
Late payments incur a 1.5% monthly fee. Deliveries inside the city are free above 20 kg.
</source>"""

_QUESTIONS = [
    "How long do customers have to return unopened beans, and how is the money refunded?",
    "What discount does a wholesale order of 60 kg get, and when must it be paid?",
    "Khách hàng có thể đổi túi cà phê đã mở trong bao lâu?",
    "Summarise the late payment rules for wholesale clients in two sentences.",
]

_INSTRUCTION = (
    "Answer only from the sources, cite them as [1] or [2], and say so if they do not "
    "contain the answer."
)


def chat_prompts() -> list[str]:
    """Return the RAG-style prompts, one per question, with the shared sources in front."""
    return [f"{_INSTRUCTION}\n\n{_CONTEXT}\n\nQuestion: {question}" for question in _QUESTIONS]


def passages(count: int) -> list[str]:
    """Return count passages of about one RAG chunk (~150 words) each."""
    sentence = (
        "Lumen Coffee roasts single-origin beans every Monday and ships them within two days; "
        "wholesale clients receive a monthly statement and may change their blend at any time. "
    )
    return [f"Passage {i}. " + sentence * 6 for i in range(count)]
