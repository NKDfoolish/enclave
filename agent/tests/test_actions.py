from agent.domain.actions import ACTION_SAVE_DRAFT, DraftArgs, args_hash, requires_approval


def test_args_hash_matches_the_core_api():
    # api/internal/agent/domain/domain_test.go pins the same value: change both or neither.
    got = args_hash(ACTION_SAVE_DRAFT, DraftArgs(title="Reply", content="Hello"))
    assert got == "0968b04dafdfa5409540398ea639910dc1a9421d865a26ef2b5181da0d2c33c5"


def test_moving_text_between_fields_changes_the_hash():
    a = args_hash(ACTION_SAVE_DRAFT, DraftArgs(title="ab", content="c"))
    b = args_hash(ACTION_SAVE_DRAFT, DraftArgs(title="a", content="bc"))
    assert a != b


def test_writes_and_unknown_actions_need_approval():
    assert requires_approval(ACTION_SAVE_DRAFT)
    assert requires_approval("delete_everything")
