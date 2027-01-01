import { Link } from "@tanstack/react-router";
import { createContext, type ReactNode, use } from "react";
import { FormattedMessage, useIntl } from "react-intl";

import type { TextId } from "../texts/texts";
import { Icon } from "../ui/icons";
import { Title } from "../ui/title";

/** The place of every page: as wide as its text needs, beside the sidebar. */
export const pageClass =
  "enter mx-auto grid max-w-296 grid-cols-1 gap-6 px-4 pt-5 pb-28 wide:px-8 wide:pt-6 wide:pb-10";

/** The settings show some pages too. There, the heading belongs to them. */
export const InSettings = createContext(false);

export function Page({
  title,
  intro,
  action,
  children,
}: {
  title: TextId;
  intro?: TextId;
  action?: ReactNode;
  children: ReactNode;
}) {
  const intl = useIntl();
  const isInSettings = use(InSettings);
  const Frame = isInSettings ? "section" : "main";
  return (
    <Frame className={isInSettings ? "enter grid grid-cols-1 gap-5" : pageClass}>
      <div className="flex flex-wrap items-center gap-x-4 gap-y-3">
        <div className={`flex min-w-0 flex-1 basis-64 gap-2 ${intro ? "" : "items-center"}`}>
          {isInSettings && (
            <Link
              to="/settings"
              aria-label={intl.formatMessage({ id: "settingsBack" })}
              className="state press -ml-2.5 grid size-11 shrink-0 place-items-center rounded-full text-on-surface-variant"
            >
              <Icon name="back" />
            </Link>
          )}
          <div className={`grid gap-1 ${isInSettings && intro ? "pt-2.5" : ""}`}>
            <Title id={title} isSecond={isInSettings} />
            {intro && (
              <p className="max-w-[65ch] text-on-surface-variant">
                <FormattedMessage id={intro} />
              </p>
            )}
          </div>
        </div>
        {action}
      </div>
      {children}
    </Frame>
  );
}
