package agent

// Internal reviews (aicrew task 01a2607b-34e1; docs/DESIGN-HOST-BOUNDARY.md,
// 12.2): a review by a holder of the architect or reviewer role in the
// team is a record on the task in aimem, which aicrewd reads and counts. It
// is never posted on the forge, where any account could write one.

// internalReviewRule is ROLES.md's rule on internal reviews, every member's.
const internalReviewRule = "A review of a pull request by a holder of the architect or reviewer role in the team is " +
	"recorded on its task in aimem with aimem's `add_task_review`: the task's ID, the pull request's URL, the full " +
	"head SHA you reviewed (never an abbreviation), the verdict (`READY_FOR_HUMAN_MERGE`, `RETURN_TO_IMPLEMENTATION` " +
	"or `REVIEW_COULD_NOT_RUN`), the level, the review's Markdown as its body, the attempt's ID as `attempt_id`, and " +
	"an `idempotency_key` of your own, the same one when you retry the same record. The hub stamps you as the " +
	"writer; a record is never changed, so a correction is a new record, and only your latest record at a head " +
	"counts. `list_task_reviews` reads the task's records. aicrewd counts a record only when its writer holds the " +
	"architect or reviewer role in the team and is not the worker of any attempt on that task or that pull request, " +
	"and only at the pull request's current head. A role holder who is not the author records the review on the " +
	"task only: never post it on the forge, as a comment, a review or a label." + forgePostInterim

// forgePostInterim is the one departure from the task's outcome the
// architect allowed until the owner's word (2026-12-12): the author and the
// coordinator still post their own review on the forge, because the
// launcher's merge under rule A reads it there. It goes with the
// launcher's gates when the merge moves to the hub.
const forgePostInterim = " The attempt's worker and the coordinator record their own high review on the task the " +
	"same way, and still post it on the forge as the pull-request rule says: the forge post stays only while the " +
	"launcher's merge reads it, and is removed when the merge moves to the hub. The worker's own record never counts " +
	"as an internal review."
