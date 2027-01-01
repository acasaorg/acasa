import { useQuery } from "@tanstack/react-query";
import { Link } from "@tanstack/react-router";
import { FormattedMessage, useIntl } from "react-intl";

import { updates } from "../../server";
import { buttonClass } from "../../ui/button";
import { Card } from "../../ui/card";
import { IconCircle } from "../../ui/icons";
import { newsOf } from "./news";
import { Result } from "./result";

/** What an admin should know about updates without asking. Usually nothing. */
export function UpdateLine() {
  const intl = useIntl();
  const { data: now } = useQuery(updates);
  if (!now) return null;
  if (now.result) return <Result result={now.result} />;
  const news = newsOf(intl, now);
  return (
    news && (
      <Card className="flex flex-wrap items-center gap-4">
        <IconCircle name="updates" />
        <p className="min-w-0 flex-1 basis-48 font-medium">{news}</p>
        <Link
          to="/settings/$section"
          params={{ section: "updates" }}
          className={buttonClass("tonal")}
        >
          <FormattedMessage id="updateShow" />
        </Link>
      </Card>
    )
  );
}
