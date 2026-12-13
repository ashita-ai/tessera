import { useState } from "react";
import { Outlet, useNavigate } from "react-router-dom";
import { Sidebar } from "./Sidebar";
import { Header } from "./Header";
import { RegisterServiceModal } from "@/components/shared/RegisterServiceModal";

export function Shell() {
  const [registerOpen, setRegisterOpen] = useState(false);
  const navigate = useNavigate();

  return (
    <div className="flex h-screen overflow-hidden bg-bg">
      <Sidebar />
      <div className="flex min-w-0 flex-1 flex-col">
        <Header onOpenRegisterService={() => setRegisterOpen(true)} />
        <main className="flex-1 overflow-y-auto p-6">
          <div className="mx-auto max-w-[1440px]">
            <Outlet />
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
