import { FormattedMessage } from "react-intl";

import { Refused } from "../../server";
import { useProblemText } from "../../texts/problems";
import { Problem } from "../../ui/form";

/** Why nothing can be installed right now. */
export function Offers({ offers }: { offers: string | undefined }) {
  const say = useProblemText();
  switch (offers) {
    case "not_yet":
    case "loading":
      return (
        <output className="rounded-tile bg-surface-container px-4.5 py-3.5">
          <FormattedMessage id={offers === "loading" ? "storeOffersLoading" : "storeOffersNone"} />
        </output>
      );
    case "unreachable":
    case "untrusted":
    case "expired":
      return <Problem>{say(new Refused(`app_list_${offers}`))}</Problem>;
    default:
      return null;
  }
}
