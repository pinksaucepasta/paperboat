import { Logo } from "@/components/logo"

/** The mark drifting from wall to wall, in another colour at each: a card with nothing to say (globals.css `.bounce-*`). */
export function BouncingLogo() {
  return (
    <div aria-hidden data-bouncing-logo className="absolute inset-0 overflow-hidden rounded-xl [container-type:size]">
      <div className="bounce-x w-15">
        <div className="bounce-y h-9">
          <div className="bounce-colour">
            <Logo className="block h-9 w-15" />
          </div>
        </div>
      </div>
    </div>
  )
}
