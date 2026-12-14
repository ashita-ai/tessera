import { Component, Suspense, type ReactNode, useLayoutEffect, useRef, useState } from "react";
import { Outlet, useLocation, useNavigate } from "react-router-dom";
import { Sidebar } from "./Sidebar";
import { Header } from "./Header";
import { RegisterServiceModal } from "@/components/shared/RegisterServiceModal";

// Keep navigation available when a page fails, including an old tab that
// requests a bundle removed by a server upgrade.
class PageBoundary extends Component<{ children: ReactNode }> {
  state = { failed: false };

  static getDerivedStateFromError() {
    return { failed: true };
  }

  render() {
    if (!this.state.failed) return this.props.children;
    return (
      <section role="alert" className="space-y-3 rounded-xl border border-line bg-bg-raised p-5 text-sm text-t1">
        <h1 className="font-semibold">This page couldn’t load</h1>
        <p className="text-t2">Reload to get the latest version or choose another page from the navigation.</p>
        <button className="text-accent hover:underline" onClick={() => window.location.reload()}>Reload page</button>
      </section>
    );
  }
}

export function Shell() {
  const [menuOpen, setMenuOpen] = useState(false);
  const [registerOpen, setRegisterOpen] = useState(false);
  const navigate = useNavigate();
  const { pathname } = useLocation();
  const main = useRef<HTMLElement>(null);

  // The app scrolls inside main, outside the browser's document scroll restoration.
  useLayoutEffect(() => {
    main.current?.scrollTo(0, 0);
  }, [pathname]);

  return (
    <div className="flex h-dvh flex-col overflow-hidden bg-bg md:flex-row">
      <button
        type="button"
        className="sr-only z-50 rounded-md bg-accent font-semibold text-bg focus:not-sr-only focus:fixed focus:left-2 focus:top-2 focus:p-3"
        onClick={() => main.current?.focus()}
      >
        Skip to content
      </button>
      <Sidebar open={menuOpen} onClose={() => setMenuOpen(false)} />
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">
        <Header onOpenMenu={() => setMenuOpen(true)} onOpenRegisterService={() => setRegisterOpen(true)} />
        {/* Keep absolutely positioned screen-reader labels within the scroll pane. */}
        <main ref={main} tabIndex={-1} className="relative flex-1 overflow-y-auto p-3 sm:p-6">
          <div className="mx-auto max-w-[1440px]">
            <PageBoundary key={pathname}>
              <Suspense fallback={<div role="status" className="p-4 text-sm text-t2">Loading page…</div>}>
                <Outlet />
              </Suspense>
            </PageBoundary>
          </div>
        </main>
      </div>

      <RegisterServiceModal
        open={registerOpen}
        onClose={() => setRegisterOpen(false)}
        onCreated={(svc) => navigate(`/services/${svc.id}`)}
      />
    </div>
  );
}
