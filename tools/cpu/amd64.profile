# Reviewed Linux x86-64 baseline families. The project's review also tracks
# common x87 and SSE2 instructions for which a dedicated probe is still due.
adc add and bsf bsr bswap bt btc btr bts call cdq cdqe clc cld cmc cmp
cmpxchg cmpxchg8b cpuid cqo dec div idiv imul inc jmp lahf lea leave mov
movsx movsxd movzx mul neg not or pop popfq push pushfq rcl rcr rdtsc
ret rol ror sahf sal sar sbb shl shld shr shrd stc std sub syscall test xadd xchg xor
cmova cmovae cmovb cmovbe cmove cmovg cmovge cmovl cmovle cmovne cmovno cmovnp cmovns cmovo cmovp cmovs
ja jae jb jbe je jg jge jl jle jne jno jnp jns jo jp js
seta setae setb setbe sete setg setge setl setle setne setno setnp setns seto setp sets
movsb movsq stosb stosq cmpsb scasb
addpd addps addsd addss andnpd andnps andpd andps cmppd cmpps cmpsd cmpss
comisd comiss cvtdq2pd cvtdq2ps cvtpd2dq cvtpd2ps cvtps2dq cvtps2pd
cvtsd2si cvtsd2ss cvtsi2sd cvtsi2ss cvtss2sd cvtss2si cvttpd2dq
cvttps2dq cvttsd2si cvttss2si divpd divps divsd divss fxrstor fxsave
ldmxcsr maxpd maxps maxsd maxss minpd minps minsd minss movapd movaps
movd movdqa movdqu movhlps movlhps movmskpd movmskps movq movsd movss
movupd movups mulpd mulps mulsd mulss orpd orps paddb paddd paddq paddw
pand pandn pcmpeqb pcmpeqd pcmpeqw pcmpgtb pcmpgtd pcmpgtw pextrw pinsrw
pmaxsw pmaxub pminsw pminub pmovmskb pmullw por pshufd pshufhw pshuflw
pslld pslldq psllq psllw psrad psraw psrld psrldq psrlq psrlw psubb psubd
psubq psubw punpckhbw punpckhdq punpckhqdq punpckhwd punpcklbw punpckldq
punpcklqdq punpcklwd pxor shufpd shufps sqrtpd sqrtps sqrtsd sqrtss stmxcsr
subpd subps subsd subss ucomisd ucomiss unpckhpd unpckhps unpcklpd unpcklps xorpd xorps
fabs fadd fchs fcom fdiv fild fistp fld fld1 fldcw fldln2 fldpi fldz fmul
fnstcw fprem fprem1 fst fstp fsub fucom fxch

# User instructions for the x86-64-v2 psABI extensions.
cmpxchg16b popcnt crc32
addsubpd addsubps fisttp haddpd haddps hsubpd hsubps lddqu movddup movshdup movsldup
pabsb pabsw pabsd palignr phaddw phaddd phaddsw phsubw phsubd phsubsw pmaddubsw pmulhrsw pshufb psignb psignw psignd
blendpd blendps blendvpd blendvps dppd dpps extractps insertps movntdqa mpsadbw packusdw pblendvb pblendw
pcmpeqq pextrb pextrd pextrq phminposuw pinsrb pinsrd pinsrq pmaxsb pmaxsd pmaxud pmaxuw
pminsb pminsd pminud pminuw pmovsxbd pmovsxbq pmovsxbw pmovsxdq pmovsxwd pmovsxwq
pmovzxbd pmovzxbq pmovzxbw pmovzxdq pmovzxwd pmovzxwq pmuldq pmulld ptest roundpd roundps roundsd roundss
pcmpestri pcmpestrm pcmpistri pcmpistrm pcmpgtq

# Scalar x86-64-v3 extensions implemented before AVX.
andn bextr blsi blsmsk blsr bzhi lzcnt movbe mulx pdep pext rorx sarx shlx shrx tzcnt

# Additional baseline SIMD and x87 forms used by JVM and libc workloads.
clflush fnstenv fldenv fnsave frstor pmuludq pmulhw pmulhuw pmaddwd psadbw pavgb pavgw packuswb packsswb packssdw
paddsb paddsw paddusb paddusw psubsb psubsw psubusb psubusw
