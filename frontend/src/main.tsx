import { StrictMode, useState, useSyncExternalStore } from "react";
import { createRoot } from "react-dom/client";
import { focusManager, QueryClientProvider } from "@tanstack/react-query";
import { session } from "@/lib/api";
import { createWorkspaceClient } from "@/lib/queryInvalidation";
import { ConnectPage } from "@/pages/ConnectPage";
import App from "./App";
import "./index.css";

// Returning from a terminal may focus the window without changing tabs.
focusManager.setEventListener((notify) => {
  const refresh = () => notify();
  window.addEventListener("visibilitychange", refresh);
  window.addEventListener("focus", refresh);
  return () => {
    window.removeEventListener("visibilitychange", refresh);
    window.removeEventListener("focus", refresh);
  };
});

// Each signed-in session gets a fresh cache, including mutation responses.
function Workspace() {
  const [queryClient] = useState(createWorkspaceClient);
  return <QueryClientProvider client={queryClient}><App /></QueryClientProvider>;
}

function Root() {
  const access = useSyncExternalStore(session.subscribe, session.status);
  return access === "required" ? <ConnectPage /> : <Workspace />;
}

createRoot(document.getElementById("root")!).render(
  <StrictMode>
    <Root />
  </StrictMode>,
);
