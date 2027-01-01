import { FormattedMessage, useIntl } from "react-intl";

import type { Account } from "../../api";
import { usePreferences } from "../../shell/look";
import { useProblemText } from "../../texts/problems";
import { Button, IconButton } from "../../ui/button";
import { Problem } from "../../ui/form";
import { Icon } from "../../ui/icons";
import { tell } from "../../ui/message";
import { Sheet } from "../../ui/sheet";
import {
  canMove,
  defaultLayoutFor,
  moveWidget,
  placeOf,
  resizeWidget,
  resolveLayout,
  toggleWidget,
  widgetLabelId,
} from "./layout";

/** What the home screen shows, and in which order. */
export default function CustomizeSheet({
  role,
  onClose,
}: {
  role: Account["role"];
  onClose: () => void;
}) {
  const intl = useIntl();
  const say = useProblemText();
  const { preferences, isKnown, change, error } = usePreferences();
  const layout = resolveLayout(role, preferences.home_layout);

  // The sheet closes, because a message can't be reached beside it.
  const reset = () => {
    const before = preferences.home_layout;
    change({ home_layout: defaultLayoutFor(role) });
    onClose();
    tell("homeResetDone", undefined, () => change({ home_layout: before }));
  };

  return (
    <Sheet
      title={<FormattedMessage id="homeCustomizeTitle" />}
      description={<FormattedMessage id="homeCustomizeIntro" />}
      onClose={onClose}
    >
      {error && <Problem>{say(error)}</Problem>}
      <ul className="rows">
        {isKnown &&
          layout.map(({ id, visible, size }) => {
            const label = intl.formatMessage({ id: widgetLabelId(id) });
            return (
              <li key={id} className="flex items-center gap-1 py-2 pr-2 pl-4">
                <label className="flex min-h-11 min-w-0 flex-1 cursor-pointer items-center gap-3 font-medium">
                  <input
                    type="checkbox"
                    className="size-5 shrink-0 accent-primary"
                    checked={visible}
                    onChange={() => change({ home_layout: toggleWidget(layout, id) })}
                  />
                  {label}
                </label>
                {placeOf(id) === "cards" && (
                  <Button
                    look="quiet"
                    className="px-3.5"
                    onClick={() =>
                      change({
                        home_layout: resizeWidget(layout, id, size === "wide" ? "compact" : "wide"),
                      })
                    }
                  >
                    <FormattedMessage
                      id={size === "wide" ? "homeWidgetSizeWide" : "homeWidgetSizeCompact"}
                    />
                  </Button>
                )}
                {([-1, 1] as const).map((direction) => (
                  <IconButton
                    key={direction}
                    label={intl.formatMessage(
                      { id: direction < 0 ? "homeWidgetMoveUp" : "homeWidgetMoveDown" },
                      { name: label },
                    )}
                    disabled={!canMove(layout, id, direction)}
                    onClick={() => change({ home_layout: moveWidget(layout, id, direction) })}
                  >
                    <Icon name={direction < 0 ? "up" : "down"} />
                  </IconButton>
                ))}
              </li>
            );
          })}
      </ul>
      <div className="flex flex-wrap justify-end gap-3">
        <Button look="outline" onClick={reset}>
          <FormattedMessage id="homeCustomizeReset" />
        </Button>
        <Button look="tonal" onClick={onClose}>
          <FormattedMessage id="closeLabel" />
        </Button>
      </div>
    </Sheet>
  );
}
