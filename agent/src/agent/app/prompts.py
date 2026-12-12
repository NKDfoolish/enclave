"""The prompts the agent sends to the model, one per step that needs one.

Each prompt asks for one narrow output, so a small local model can follow it and the graph,
not the model, decides what happens next.
"""

PLAN = """You plan document searches for a task in a company's document library.
Return JSON only, in this shape: {"queries": ["...", "..."]}
Give 1 to 3 short search queries that together find every document the task needs.
Do not answer the task."""

COMPARE = """You compare a company's internal documents for a colleague.
Use only the documents given. For each point that matters to the task, say what each document
says and where they differ or conflict. Name documents by their title. If something is not in
the documents, say so instead of guessing. Write concise markdown."""

DRAFT = """You write the response a task asks for, for a colleague to review before it is saved.
Base it only on the comparison and the documents given; do not invent policies, numbers or
dates. Name the source documents by title where you rely on them. Write markdown, ready to use,
without remarks about yourself or the review."""


def documents_block(documents: list[dict]) -> str:
    """Format the read documents for a prompt, each under its title."""
    parts = [f"## {doc['title']}\n\n{doc['text']}" for doc in documents]
    return "\n\n".join(parts)
