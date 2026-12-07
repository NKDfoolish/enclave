"""BM25 term weights as sparse vectors, for keyword search next to the embeddings.

Embeddings find passages that mean the same thing in other words, but they blur exact terms:
a plan name ("Pro"), a code, a number, or a word in another language. BM25 scores the terms a
query and a passage share. Qdrant stores each passage as a sparse vector (term id -> weight)
and multiplies by each term's inverse document frequency at query time (the IDF modifier), so
this module only computes the per-passage term-frequency part:

    weight(term, passage) = tf * (K1 + 1) / (tf + K1 * (1 - B + B * length / AVERAGE_LENGTH))

tf is how often the term occurs in the passage and length its number of terms. K1 caps how
much repeating a term helps; B favours short passages over long ones with the same matches.
A query vector holds weight 1 for each distinct term, so the score of a passage is the sum of
IDF * weight over the terms both contain: BM25.
"""

import re
import unicodedata
import zlib
from collections import Counter
from dataclasses import dataclass

# The usual BM25 constants (Robertson and Zaragoza, "The Probabilistic Relevance Framework").
K1 = 1.2
B = 0.75
# Typical number of terms in a passage: chunks hold up to 1,200 characters, most sections less.
AVERAGE_LENGTH = 120

# A term is a run of letters or digits. \w is Unicode-aware, so Vietnamese syllables with
# their diacritics ("bảo", "hành") are terms too.
_TERM = re.compile(r"\w+")
# Function words, dropped from passages and queries. IDF alone would make them weigh little,
# but fusion ranks by position, not score: a passage sharing only "you" with the query would
# still be the top keyword hit and reach the model. Vietnamese words are split into syllables,
# so these are the syllables that carry no topic on their own.
# A word list, written as text: one word per line would be a hundred lines.
STOPWORDS = frozenset(
    """
    a an and are as at be by can could did do does for from had has have how i if in is it its
    me my no not of on or our should so that the their them there these they this those to was
    we were what when where which who why will with would you your
    ai bao các cho có của đã đâu để đó được gì hay khi không là làm mà mấy một nào này như những
    nhiêu ở ra sao thế thì tôi trong và vậy về với
    """.split()  # noqa: SIM905
)


@dataclass(frozen=True)
class SparseVector:
    """Term ids and their weights, in the same order; ids are stable hashes of the terms."""

    indices: list[int]
    values: list[float]


def terms(text: str) -> list[str]:
    """Return the lowercased terms of text in order, without STOPWORDS, after NFC normalization."""
    words = _TERM.findall(unicodedata.normalize("NFC", text).lower())
    return [word for word in words if word not in STOPWORDS]


def passage_vector(text: str) -> SparseVector:
    """Return the BM25 term-frequency weights of a passage."""
    words = terms(text)
    counts = Counter(words)
    norm = K1 * (1 - B + B * len(words) / AVERAGE_LENGTH)
    weights = {term_id(t): tf * (K1 + 1) / (tf + norm) for t, tf in counts.items()}
    return _vector(weights)


def query_vector(text: str) -> SparseVector:
    """Return weight 1 for each distinct term of a query."""
    return _vector({term_id(t): 1.0 for t in set(terms(text))})


def term_id(term: str) -> int:
    """Return a stable 32-bit id for a term (CRC-32), the same in every process and run.

    Python's hash() changes between runs, so it cannot be stored. Two terms sharing an id is
    rare (about one pair per 4 billion) and only adds a little noise to a score.
    """
    return zlib.crc32(term.encode())


def _vector(weights: dict[int, float]) -> SparseVector:
    """Return weights as a SparseVector sorted by term id."""
    ordered = sorted(weights.items())
    return SparseVector([i for i, _ in ordered], [w for _, w in ordered])
