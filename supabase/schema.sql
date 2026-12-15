create table if not exists public.drum_patterns (
  id uuid primary key,
  user_id uuid not null default auth.uid() references auth.users (id) on delete cascade,
  name text not null check (char_length(name) between 1 and 60),
  bpm integer not null check (bpm between 60 and 180),
  swing integer not null check (swing between 0 and 45),
  pattern jsonb not null,
  updated_at timestamptz not null default now()
);

create index if not exists drum_patterns_user_updated_idx
  on public.drum_patterns (user_id, updated_at desc);

alter table public.drum_patterns enable row level security;

drop policy if exists "Users manage their own drum patterns" on public.drum_patterns;
create policy "Users manage their own drum patterns"
  on public.drum_patterns
  for all
  to authenticated
  using ((select auth.uid()) = user_id)
  with check ((select auth.uid()) = user_id);

grant select, insert, update, delete on public.drum_patterns to authenticated;
