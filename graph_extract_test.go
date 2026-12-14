package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// dumpGraph writes what an extractor found, one fact a line, for tests to look for.
func dumpGraph(fg *FileGraph) string {
	var b strings.Builder
	for _, s := range fg.Syms {
		exp := ""
		if s.Exported {
			exp = " exported"
		}
		fmt.Fprintf(&b, "sym %s %s%s @%d-%d\n", s.Kind, s.qual(), exp, s.Line, s.End)
	}
	in := func(i int) string {
		if i >= 0 && i < len(fg.Syms) {
			return " in " + fg.Syms[i].qual()
		}
		return ""
	}
	for _, r := range fg.Refs {
		fmt.Fprintf(&b, "%s %s @%d%s\n", r.Kind, r.To, r.Line, in(r.Sym))
	}
	for _, r := range fg.Imports {
		fmt.Fprintf(&b, "import %s\n", r.Spec)
	}
	for _, x := range fg.Ifaces {
		fmt.Fprintf(&b, "%s %s @%d%s\n", x.Kind, x.Key, x.Line, in(x.Sym))
	}
	return b.String()
}

func TestGraphExtractors(t *testing.T) {
	cases := []struct {
		path, src string
		want      []string
		not       []string
	}{
		{"src/api/users.ts", `import express from "express";
import { hash } from "./lib/hash";
import axios from 'axios';
const router = express.Router();

export class UserService {
  async create(name: string) {
    const id = "x"; // "fake(" in a comment: no call
    await axios.post(` + "`${API}/v1/users/${id}/roles`" + `, { name });
    return hash(name);
  }
}

export function signup(req, res) {
  fetch("/v1/signup", { method: "POST" });
  return new UserService().create(req.body.name);
}
const helper = (x) => x * 2;
router.get("/users/:id", getUser);
app.post('/v1/login', async (req, res) => { res.send(signup(req, res)); });
producer.send({ topic: "user.created", messages: [] });
consumer.subscribe({ topic: "order.paid" });
const q = process.env.DATABASE_URL;
const sql = "SELECT * FROM users WHERE id = $1";
`, []string{
			"sym class UserService exported @6-12", "sym method UserService.create exported @7-11", "sym func signup exported @14-17", "sym func helper @18-18",
			"call hash @10 in UserService.create", "call create @16 in signup", "uses UserService @16 in signup", "call signup @20",
			"import express", "import ./lib/hash", "import axios",
			"http_call POST /v1/users/{}/roles @9 in UserService.create", "http_call POST /v1/signup @15 in signup",
			"http_route GET /users/{} @19", "http_route POST /v1/login @20",
			"topic_pub user.created @21", "topic_sub order.paid @22", "config DATABASE_URL @23", "table users @24",
		}, []string{"call fake", "call async"}},
		{"app/users.py", `from fastapi import APIRouter
from .models import User
import requests
import os

router = APIRouter(prefix="/v1")

class UserService:
    def create(self, name):
        """docstring def fake(): requests.get("/x")"""
        r = requests.post(f"{BASE}/v1/users/{name}/roles", json={})
        return hash_pw(name)

    def _private(self):
        pass

@router.get("/users/{user_id}")
async def get_user(user_id: int):
    return UserService().create("x")

@app.route("/login", methods=["POST"])
def login():
    producer.send("user.created", b"x")
    os.environ.get("SECRET_KEY")

def hash_pw(p):
    return p
`, []string{
			"sym class UserService exported @8-15", "sym method UserService.create exported @9-12", "sym method UserService._private @14-15",
			"sym func get_user exported @18-19", "call hash_pw @12 in UserService.create", "call create @19 in get_user",
			"import .models", "import requests", "http_call POST /v1/users/{}/roles @11 in UserService.create",
			"http_route GET /v1/users/{} @17 in get_user", "http_route POST /v1/login @21 in login", "topic_pub user.created @23 in login",
			"config SECRET_KEY @24 in login",
		}, []string{"call fake", "http_call GET /x"}},
		{"services/auth/src/users.js", "const db = require('./db');\nasync function signUp(email) {\n  return db.query(1);\n}\nfunction helper() {}\nexports.other = function () {};\nmodule.exports = { signUp, alias: helper };\n",
			[]string{"sym func signUp exported @2-4", "sym func helper exported @5-5", "import ./db"}, nil},
		{"app/urls.py", `from django.urls import path
from . import views
urlpatterns = [
    path("api/users/<int:pk>/", views.user_detail),
]
`, []string{"http_route ANY /api/users/{} @4"}, nil},
		{"src/main/java/com/acme/users/UserController.java", `package com.acme.users;

import com.acme.common.Hash;

@RestController
@RequestMapping("/v1/users")
public class UserController {
    @GetMapping("/{id}")
    public User get(@PathVariable String id) {
        return service.find(id);
    }

    @PostMapping
    public User create(@RequestBody User u) {
        kafkaTemplate.send("user.created", u);
        return service.save(u);
    }

    @KafkaListener(topics = "order.paid")
    void onPaid(String msg) { audit(msg); }
}

@Entity
@Table(name = "app_users")
class User {}
`, []string{
			"sym class UserController exported", "sym method UserController.get exported @9-11", "sym method UserController.onPaid @20-20",
			"call find @10 in UserController.get", "import com.acme.common.Hash",
			"http_route GET /v1/users/{} @8 in UserController.get", "http_route POST /v1/users @13 in UserController.create",
			"topic_pub user.created @15", "topic_sub order.paid @19 in UserController.onPaid", "table app_users @24",
		}, []string{"http_route ANY /v1/users/v1/users", "call GetMapping", "call RequestMapping"}},
		{"src/main/kotlin/Orders.kt", `package com.acme.orders

import com.acme.users.UserClient

class OrderService(private val client: UserClient) {
    fun place(id: String): Order {
        return save(client.fetchUser(id))
    }
    private fun save(u: User): Order = Order(u)
}

fun Route.orders() {
    get("/v1/orders/{id}") { call.respond(OrderService(c).place("x")) }
}
`, []string{"sym class OrderService exported", "sym method OrderService.place exported @6-8", "sym method OrderService.save @9-9",
			"call fetchUser @7 in OrderService.place", "import com.acme.users.UserClient", "http_route GET /v1/orders/{} @13 in orders"}, nil},
		{"app/controllers/users_controller.rb", `require "json"
require_relative "lib/hash"

class UsersController < ApplicationController
  def show
    @user = User.find(params[:id])
    HTTParty.get("https://api.acme.com/v1/accounts/#{@user.id}")
  end

  private

  def secret
    ENV["API_KEY"]
  end
end
`, []string{"sym class UsersController exported @4-15", "sym method UsersController.show exported @5-8", "sym method UsersController.secret @12-14",
			"call find @6 in UsersController.show", "import relative:lib/hash", "http_call GET /v1/accounts/{} @7 in UsersController.show",
			"config API_KEY @13"}, nil},
		{"config/routes.rb", `Rails.application.routes.draw do
  get "/health", to: "health#show"
  resources :users
  namespace :api do
    post "/login", to: "sessions#create"
  end
end
`, []string{"http_route GET /health @2", "http_route GET /users/{} @3", "http_route DELETE /users/{} @3", "http_route POST /api/login @5"}, nil},
		{"src/server.rs", `use crate::db::pool;
use serde::Deserialize;
mod handlers;

pub struct Server { port: u16 }

impl Server {
    pub fn new(port: u16) -> Self { Server { port } }
    fn route(&self) {
        let app = Router::new().route("/v1/items/:id", get(get_item).post(create_item));
        reqwest::get("https://auth.acme.com/v1/verify");
    }
}

pub async fn get_item() -> String { pool().query("x"); "x".to_string() }
`, []string{"sym struct Server exported", "sym method Server.new exported @8-8", "sym method Server.route @9-12", "sym func get_item exported",
			"call pool @15 in get_item", "import crate::db::pool", "import mod:handlers",
			"http_route GET /v1/items/{} @10", "http_route POST /v1/items/{} @10", "http_call GET /v1/verify @11 in Server.route"}, nil},
		{"Controllers/InvoicesController.cs", `using System.Net.Http;
using Acme.Billing.Models;

namespace Acme.Billing.Controllers
{
    [ApiController]
    [Route("api/[controller]")]
    public class InvoicesController : ControllerBase
    {
        [HttpGet("{id}")]
        public async Task<Invoice> Get(int id)
        {
            var r = await _http.GetAsync($"{_base}/v1/users/{id}");
            return Load(id);
        }

        [HttpPost]
        public IActionResult Create(Invoice inv) => Ok(Save(inv));

        private Invoice Load(int id) { return null; }
    }
}
`, []string{"sym class InvoicesController exported", "sym method InvoicesController.Get exported @11-15", "sym method InvoicesController.Load @20-20",
			"call Load @14 in InvoicesController.Get", "import Acme.Billing.Models", "http_route GET /api/invoices/{} @10 in InvoicesController.Get",
			"http_route POST /api/invoices @17 in InvoicesController.Create", "http_call GET /v1/users/{} @13 in InvoicesController.Get"},
			[]string{"call HttpGet", "call Route"}},
		{"routes/web.php", `<?php
namespace App\Http\Controllers;

use App\Models\User;

class UserController extends Controller
{
    public function show($id)
    {
        $r = Http::get("https://auth.acme.com/v1/users/{$id}");
        return $this->render(User::find($id));
    }

    private function render($u) { return $u; }
}

Route::get('/users/{id}', [UserController::class, 'show']);
Route::resource('photos', PhotoController::class);
`, []string{"sym class UserController exported", "sym method UserController.show exported @8-12", "sym method UserController.render @14-14",
			"call render @11 in UserController.show", `import App\Models\User`, "http_call GET /v1/users/{} @10 in UserController.show",
			"http_route GET /users/{} @17", "http_route GET /photos @18", "http_route DELETE /photos/{} @18"}, nil},
		{"internal/api/server.go", `package api

import (
	"fmt"
	"net/http"
	"os"

	"github.com/acme/auth/internal/store"
	"github.com/go-chi/chi/v5"
)

type Server struct{ db *store.DB }

func (s *Server) Routes() http.Handler {
	r := chi.NewRouter()
	r.Get("/v1/users/{id}", s.getUser)
	r.Route("/v1/orgs", func(r chi.Router) {
		r.Post("/", s.createOrg)
	})
	http.HandleFunc("POST /v1/login", s.login)
	return r
}

func (s *Server) getUser(w http.ResponseWriter, r *http.Request) {
	u := s.db.Find(r.PathValue("id"))
	resp, _ := http.Get(fmt.Sprintf("%s/v1/billing/%s", base, u.ID))
	_ = resp
	os.Getenv("STRIPE_KEY")
}

func (s *Server) createOrg(w http.ResponseWriter, r *http.Request) { helper() }
func (s *Server) login(w http.ResponseWriter, r *http.Request)     {}
func helper()                                                       {}
`, []string{"sym struct Server exported", "sym method Server.Routes exported @14-22", "sym method Server.getUser @24-29", "sym func helper @33-33",
			"call helper @31 in Server.createOrg", "call Find @25 in Server.getUser", "import go:github.com/acme/auth/internal/store",
			"http_route GET /v1/users/{} @16 in Server.Routes", "http_route POST /v1/orgs @18 in Server.Routes", "http_route POST /v1/login @20 in Server.Routes",
			"http_call GET /v1/billing/{} @26 in Server.getUser", "config STRIPE_KEY @28 in Server.getUser"}, nil},
		{"proto/auth.proto", `syntax = "proto3";
package acme.auth.v1;
import "common/types.proto";
service AuthService {
  rpc Login (LoginRequest) returns (LoginReply);
}
`, []string{"sym service AuthService exported", "import proto:common/types.proto", "grpc_service acme.auth.v1.AuthService @4", "grpc_service acme.auth.v1.AuthService/Login @5"}, nil},
		{"web/grpc_client.go", `package web

import "google.golang.org/grpc"

func login(conn *grpc.ClientConn) { c := authv1.NewAuthServiceClient(conn); c.Login(ctx, req) }
`, []string{"grpc_call AuthService"}, nil},
		{"schema/schema.graphql", `type Query {
  user(id: ID!): User
}
type Mutation {
  signup(input: SignupInput!): User
}
`, []string{"graphql Query.user @2", "graphql Mutation.signup @5"}, nil},
		{"src/ops.ts", "import { gql } from \"@apollo/client\";\nexport const GET_USER = gql`\n  query GetUser($id: ID!) {\n    user(id: $id) { id }\n  }\n`;\n",
			[]string{"graphql_op Query.user @3"}, nil},
		{"db/migrations/001.sql", "CREATE TABLE IF NOT EXISTS public.users (id bigint);\ncreate table orders (id int);\n", []string{"table users @1", "table orders @2"}, nil},
		{"prisma/schema.prisma", "model User {\n  id Int @id\n  @@map(\"app_users\")\n}\nmodel Order { id Int @id }\n", []string{"table app_users", "table order"}, nil},
		{"package.json", `{"name": "@acme/web-client", "dependencies": {"axios": "^1", "@acme/auth-sdk": "2.0.0"}}`,
			[]string{"package_pub npm:@acme/web-client", "package_import npm:@acme/auth-sdk", "package_import npm:axios"}, nil},
		{"go.mod", "module github.com/acme/auth\n\ngo 1.22\n\nrequire (\n\tgithub.com/acme/common v1.2.0\n)\n",
			[]string{"package_pub go:github.com/acme/auth @1", "package_import go:github.com/acme/common"}, nil},
		{"app/api/users/[id]/route.ts", "export async function GET(req: Request) { return Response.json({}); }\nexport async function POST(req: Request) {}\n",
			[]string{"http_route GET /api/users/{} @1 in GET", "http_route POST /api/users/{} @2 in POST"}, nil},
	}
	for _, c := range cases {
		got := dumpGraph(extractFile(c.path, []byte(c.src)))
		for _, w := range c.want {
			if !strings.Contains(got, w) {
				t.Errorf("%s: missing %q in:\n%s", c.path, w, got)
			}
		}
		for _, w := range c.not {
			if strings.Contains(got, w) {
				t.Errorf("%s: unexpected %q in:\n%s", c.path, w, got)
			}
		}
	}
}

// Keys normalize so a client and a server written in different languages meet: :id, {id}, ${id}, <int:id> and a
// base URL from a variable all read the same.
func TestHTTPKeys(t *testing.T) {
	for _, c := range []struct{ method, raw, want string }{
		{"post", "/v1/users/:id", "POST /v1/users/{}"},
		{"GET", "/v1/users/{id}/", "GET /v1/users/{}"},
		{"get", "${API}/v1/Users/${user.id}?x=1", "GET /v1/users/{}"},
		{"", "https://auth.acme.com/v1/users/<int:pk>", "ANY /v1/users/{}"},
		{"GET", "{_base}/v1/users/{id}", "GET /v1/users/{}"},
		{"GET", "#{base}/v1/accounts/#{id}", "GET /v1/accounts/{}"},
		{"GET", "%s/v1/billing/%d", "GET /v1/billing/{}"},
	} {
		if got, ok := normHTTPKey(c.method, c.raw); !ok || got != c.want {
			t.Errorf("normHTTPKey(%q, %q) = %q %v, want %q", c.method, c.raw, got, ok, c.want)
		}
	}
	if _, ok := normHTTPKey("GET", "not a path at all"); ok {
		t.Error("prose read as a path")
	}
	for _, c := range []struct {
		call, route string
		want        int
	}{
		{"POST /v1/users/{}", "POST /v1/users/{}", 3},
		{"ANY /v1/users/{}", "DELETE /v1/users/{}", 3},
		{"GET /v1/users/{}", "POST /v1/users/{}", 0},      // methods disagree
		{"GET /api/v1/users/{}", "GET /v1/users/{}", 2},   // the call's path ends with the route (a gateway prefix)
		{"GET /v1/users", "GET /v1/orgs", 0},              // different paths
		{"GET /{}", "GET /v1/users", 0},                   // all parameter: too weak
		{"GET /x/users", "GET /users", 0},                 // a one-segment route is too weak for a suffix
		{"GET /v1/{}/roles", "GET /v1/users/{}/roles", 3}, // a call's parameter may stand for more than one segment
		{"GET /v1/users/{}/roles", "GET /v1/users/{}/roles", 3},
	} {
		if got := httpMatch(c.call, c.route); got != c.want {
			t.Errorf("httpMatch(%q, %q) = %d, want %d", c.call, c.route, got, c.want)
		}
	}
}

// prism ships as one static binary: no file of the package may use cgo.
func TestNoCgo(t *testing.T) {
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		b, _ := os.ReadFile(f)
		if strings.Contains(string(b), "import \"C\"") {
			t.Errorf("%s imports C", f)
		}
	}
}
