import type { ReactNode } from "react";
import { FormattedMessage } from "react-intl";

import type { TextId } from "../texts/texts";
import { Title } from "../ui/title";

/** Every page except home, whose wall is much larger. */
export function Page({
  title,
  intro,
  children,
}: {
  title: TextId;
  intro?: TextId;
  children: ReactNode;
}) {
  return (
    <>
      <div className="bg-wall text-on-wall">
        <div className="mx-auto grid max-w-6xl gap-2 px-6 pt-6 pb-8">
          <Title id={title} />
          {intro && (
            <p>
              <FormattedMessage id={intro} />
            </p>
          )}
        </div>
      </div>
      <main className="mx-auto grid max-w-6xl gap-10 px-6 pt-8 pb-28 wide:pb-12">{children}</main>
    </>
  );
}
