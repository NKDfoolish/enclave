import pytest

from rag.domain.sparse import passage_vector, query_vector, term_id, terms


def test_terms_are_lowercased_words_with_vietnamese_diacritics_kept():
    assert terms("Gói Pro: bảo hành 24 tháng!") == ["gói", "pro", "bảo", "hành", "24", "tháng"]


def test_function_words_are_not_terms():
    assert terms("What do you accept?") == ["accept"]
    assert terms("Trung tâm bảo hành ở đâu?") == ["trung", "tâm", "bảo", "hành"]


def test_composed_and_decomposed_accents_give_the_same_term():
    composed = "hành"
    decomposed = "hành"  # "a" followed by a combining grave accent
    assert terms(decomposed) == terms(composed)


def test_term_ids_are_stable_across_runs():
    # CRC-32 of "pro"; Python's hash() would change between processes.
    assert term_id("pro") == 1807013631


def test_repeating_a_term_helps_less_and_less():
    once = dict(zip(*vars(passage_vector("pro plan")).values(), strict=True))
    thrice = dict(zip(*vars(passage_vector("pro pro pro plan")).values(), strict=True))
    pro = term_id("pro")
    assert once[pro] < thrice[pro] < 3 * once[pro]


def test_a_term_weighs_more_in_a_short_passage_than_in_a_long_one():
    short = passage_vector("pro plan")
    long = passage_vector("pro plan " + "other words " * 100)
    pro = term_id("pro")
    assert short.values[short.indices.index(pro)] > long.values[long.indices.index(pro)]


def test_query_vector_has_one_weight_per_distinct_term_sorted_by_id():
    vector = query_vector("Do Pro pro cleaning")
    assert vector.values == [1.0, 1.0]
    assert vector.indices == sorted([term_id("pro"), term_id("cleaning")])


@pytest.mark.parametrize("text", ["", "  ...  "])
def test_text_without_terms_gives_an_empty_vector(text):
    assert query_vector(text).indices == []
